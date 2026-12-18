package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// convertShareLinks is all-or-nothing: an unsupported node never disappears.
func convertShareLinks(text string) ([]byte, error) {
	if len(text) > maxProfileBytes {
		return nil, errors.New("节点列表超过 8 MiB")
	}
	text = strings.TrimSpace(text)
	if !strings.Contains(text, "://") {
		decoded, err := decodeShareBase64(text)
		if err != nil {
			return nil, errors.New("请输入分享链接或 Base64 节点列表")
		}
		text = string(decoded)
	}
	var proxies []map[string]any
	var names []string
	seen := map[string]bool{"DIRECT": true, "REJECT": true, "REJECT-DROP": true, "PASS": true, "COMPATIBLE": true, "GLOBAL": true}
	for line, value := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		value = strings.TrimSpace(value)
		if value == "" || strings.HasPrefix(value, "#") {
			continue
		}
		if len(proxies) == 10000 {
			return nil, errors.New("节点数量超过 10000")
		}
		proxy, err := parseShareLink(value)
		if err != nil {
			return nil, fmt.Errorf("第 %d 行：%w", line+1, err)
		}
		name, _ := proxy["name"].(string)
		if name == "" {
			name = fmt.Sprintf("%s:%v", proxy["server"], proxy["port"])
		}
		original := name
		for suffix := 2; seen[name]; suffix++ {
			name = fmt.Sprintf("%s (%d)", original, suffix)
		}
		seen[name] = true
		proxy["name"] = name
		proxies, names = append(proxies, proxy), append(names, name)
	}
	if len(proxies) == 0 {
		return nil, errors.New("节点列表为空")
	}
	group := "节点选择"
	for seen[group] {
		group += "_"
	}
	data, err := yaml.Marshal(map[string]any{
		"mode": "rule", "mixed-port": 7890, "proxies": proxies,
		"proxy-groups": []map[string]any{{"name": group, "type": "select", "proxies": names}},
		"rules":        []string{"MATCH," + group},
	})
	if err != nil {
		return nil, err
	}
	if len(data) > maxProfileBytes {
		return nil, errors.New("转换后的配置超过 8 MiB")
	}
	return data, nil
}

func decodeShareBase64(value string) ([]byte, error) {
	value = strings.Join(strings.Fields(value), "")
	for _, encoding := range []*base64.Encoding{base64.RawStdEncoding, base64.StdEncoding, base64.RawURLEncoding, base64.URLEncoding} {
		if data, err := encoding.DecodeString(value); err == nil && utf8.Valid(data) {
			return data, nil
		}
	}
	return nil, errors.New("Base64 编码无效")
}

func parseShareLink(value string) (map[string]any, error) {
	scheme, payload, ok := strings.Cut(value, "://")
	if !ok {
		return nil, errors.New("缺少链接协议")
	}
	scheme = strings.ToLower(scheme)
	if scheme == "vmess" {
		return parseVMessShare(payload)
	}
	if scheme == "ssr" {
		return parseSSRShare(payload)
	}
	if scheme == "ss" {
		// Legacy SS encodes the entire authority; SIP002 encodes only userinfo.
		authority, fragment, _ := strings.Cut(payload, "#")
		if !strings.Contains(authority, "@") {
			data, err := decodeShareBase64(authority)
			if err != nil {
				return nil, errors.New("SS 编码无效")
			}
			authority := string(data)
			separator := strings.LastIndex(authority, "@")
			if separator < 0 {
				return nil, errors.New("SS 用户信息无效")
			}
			userinfo, address, ok := authority[:separator], authority[separator+1:], true
			cipher, password, hasPassword := strings.Cut(userinfo, ":")
			if !ok || !hasPassword {
				return nil, errors.New("SS 用户信息无效")
			}
			payload = url.UserPassword(cipher, password).String() + "@" + address
			if fragment != "" {
				payload += "#" + fragment
			}
		}
	}
	link, err := url.Parse(scheme + "://" + payload)
	if err != nil || link.User == nil || link.User.Username() == "" || link.Hostname() == "" || link.Path != "" && link.Path != "/" {
		return nil, errors.New("节点链接格式无效")
	}
	port, err := strconv.Atoi(link.Port())
	if link.Port() == "" && (scheme == "hy2" || scheme == "hysteria2" || scheme == "tuic") {
		port, err = 443, nil
	}
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("节点端口应为 1–65535")
	}
	query, err := url.ParseQuery(link.RawQuery)
	if err != nil {
		return nil, errors.New("节点参数编码无效")
	}
	for _, values := range query {
		if len(values) != 1 {
			return nil, errors.New("节点参数重复")
		}
	}
	proxy := map[string]any{"type": scheme, "server": link.Hostname(), "port": port, "name": link.Fragment}
	password, hasPassword := link.User.Password()
	switch scheme {
	case "ss":
		cipher := link.User.Username()
		if !hasPassword {
			decoded, err := decodeShareBase64(cipher)
			if err != nil {
				return nil, errors.New("SS 用户信息编码无效")
			}
			cipher, password, hasPassword = strings.Cut(string(decoded), ":")
		}
		if cipher == "" || !hasPassword || password == "" {
			return nil, errors.New("SS 缺少加密方式或密码")
		}
		proxy["cipher"], proxy["password"] = cipher, password
		if err := parseSSPlugin(proxy, query.Get("plugin")); err != nil {
			return nil, err
		}
		query.Del("plugin")
	case "vless":
		if hasPassword || link.User.Username() == "" {
			return nil, errors.New("VLESS 用户信息无效")
		}
		proxy["uuid"] = link.User.Username()
		if encryption := query.Get("encryption"); encryption != "" && encryption != "none" {
			return nil, errors.New("不支持此 VLESS encryption 参数")
		}
		query.Del("encryption")
		if flow := query.Get("flow"); flow != "" {
			proxy["flow"] = flow
		}
		query.Del("flow")
	case "trojan":
		proxy["password"] = link.User.Username()
		if hasPassword {
			proxy["password"] = link.User.Username() + ":" + password
		}
		proxy["tls"] = true
	case "hy2", "hysteria2":
		proxy["type"] = "hysteria2"
		proxy["password"] = link.User.Username()
		if hasPassword {
			proxy["password"] = link.User.Username() + ":" + password
		}
		for key, target := range map[string]string{"obfs": "obfs", "obfs-password": "obfs-password", "upmbps": "up", "downmbps": "down", "mport": "ports"} {
			if entry := query.Get(key); entry != "" {
				proxy[target] = entry
			}
			query.Del(key)
		}
	case "tuic":
		if !hasPassword || password == "" {
			return nil, errors.New("TUIC 缺少 UUID 或密码")
		}
		proxy["uuid"], proxy["password"] = link.User.Username(), password
		for key, target := range map[string]string{"congestion_control": "congestion-controller", "udp_relay_mode": "udp-relay-mode"} {
			if entry := query.Get(key); entry != "" {
				proxy[target] = entry
			}
			query.Del(key)
		}
		for key, target := range map[string]string{"disable_sni": "disable-sni", "reduce_rtt": "reduce-rtt"} {
			if value := query.Get(key); value != "" {
				flag, err := strconv.ParseBool(value)
				if err != nil {
					return nil, errors.New("TUIC 布尔参数无效")
				}
				proxy[target] = flag
			}
			query.Del(key)
		}
	default:
		return nil, errors.New("不支持此节点协议")
	}
	if err := applyShareTransport(proxy, query); err != nil {
		return nil, err
	}
	return proxy, nil
}

func applyShareTransport(proxy map[string]any, query url.Values) error {
	for _, values := range query {
		if len(values) != 1 {
			return errors.New("节点参数重复")
		}
	}
	security := query.Get("security")
	if security != "" && security != "none" && security != "tls" && security != "reality" {
		return errors.New("不支持此 security 参数")
	}
	if security == "tls" || security == "reality" {
		proxy["tls"] = true
	}
	if security == "reality" {
		if query.Get("pbk") == "" {
			return errors.New("Reality 缺少公钥")
		}
		proxy["reality-opts"] = map[string]string{"public-key": query.Get("pbk"), "short-id": query.Get("sid")}
	} else if query.Get("pbk") != "" || query.Get("sid") != "" {
		return errors.New("Reality 参数需要 security=reality")
	}
	serverName := firstShareValue(query, "sni", "servername", "peer")
	if serverName != "" {
		key := "servername"
		if proxy["type"] == "trojan" || proxy["type"] == "hysteria2" || proxy["type"] == "tuic" {
			key = "sni"
		}
		proxy[key] = serverName
	}
	if alpn := query.Get("alpn"); alpn != "" {
		proxy["alpn"] = strings.Split(alpn, ",")
	}
	if fingerprint := firstShareValue(query, "fp", "fingerprint", "pinSHA256"); fingerprint != "" {
		key := "client-fingerprint"
		if proxy["type"] == "hysteria2" {
			key = "fingerprint"
		}
		proxy[key] = fingerprint
	}
	for _, key := range []string{"allowInsecure", "allow_insecure", "insecure", "skip-cert-verify", "udp"} {
		if value := query.Get(key); value != "" {
			flag, err := strconv.ParseBool(value)
			if err != nil {
				return errors.New("节点布尔参数无效")
			}
			target := "skip-cert-verify"
			if key == "udp" {
				target = "udp"
			}
			proxy[target] = flag
		}
	}
	network := firstShareValue(query, "type", "network")
	if header := query.Get("headerType"); header != "" && header != "none" {
		return errors.New("不支持此 TCP 伪装类型")
	}
	if network == "" {
		network = "tcp"
	}
	switch network {
	case "tcp":
		if query.Get("path") != "" || query.Get("host") != "" || query.Get("serviceName") != "" {
			return errors.New("TCP 链接包含未支持的传输参数")
		}
	case "ws":
		proxy["network"] = "ws"
		opts := map[string]any{"path": query.Get("path")}
		if host := query.Get("host"); host != "" {
			opts["headers"] = map[string]string{"Host": host}
		}
		proxy["ws-opts"] = opts
	case "grpc":
		if query.Get("path") != "" || query.Get("host") != "" {
			return errors.New("GRPC 链接包含未支持的传输参数")
		}
		proxy["network"] = "grpc"
		proxy["grpc-opts"] = map[string]string{"grpc-service-name": query.Get("serviceName")}
	case "h2", "http":
		proxy["network"] = network
		opts := map[string]any{"path": query.Get("path")}
		if host := query.Get("host"); host != "" {
			opts["host"] = strings.Split(host, ",")
		}
		if network == "http" {
			opts["path"] = []string{query.Get("path")}
		}
		proxy[network+"-opts"] = opts
	default:
		return errors.New("不支持此传输协议")
	}
	for _, key := range []string{"security", "pbk", "sid", "sni", "servername", "peer", "alpn", "fp", "fingerprint", "pinSHA256", "allowInsecure", "allow_insecure", "insecure", "skip-cert-verify", "udp", "type", "network", "path", "host", "serviceName", "headerType"} {
		query.Del(key)
	}
	if len(query) != 0 {
		return errors.New("包含未支持的节点参数")
	}
	return nil
}

func firstShareValue(query url.Values, keys ...string) string {
	for _, key := range keys {
		if value := query.Get(key); value != "" {
			return value
		}
	}
	return ""
}

func parseSSPlugin(proxy map[string]any, text string) error {
	if text == "" {
		return nil
	}
	parts := strings.Split(text, ";")
	opts := make(map[string]any)
	for _, part := range parts[1:] {
		key, value, hasValue := strings.Cut(part, "=")
		switch key {
		case "obfs", "obfs-host", "host", "path", "mode":
			if !hasValue {
				return errors.New("SS 插件参数缺少值")
			}
			target := strings.TrimPrefix(key, "obfs-")
			if key == "obfs" {
				target = "mode"
			}
			opts[target] = value
		case "tls", "mux":
			opts[key] = true
		default:
			return errors.New("SS 插件包含未支持的参数")
		}
	}
	switch parts[0] {
	case "obfs-local", "simple-obfs":
		proxy["plugin"] = "obfs"
	case "v2ray-plugin":
		proxy["plugin"] = "v2ray-plugin"
	default:
		return errors.New("不支持此 SS 插件")
	}
	proxy["plugin-opts"] = opts
	return nil
}

func parseVMessShare(payload string) (map[string]any, error) {
	data, err := decodeShareBase64(payload)
	if err != nil {
		return nil, errors.New("VMess 编码无效")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, errors.New("VMess JSON 无效")
	}
	text := func(key string) string {
		var value string
		if json.Unmarshal(fields[key], &value) == nil {
			return value
		}
		var number json.Number
		if json.Unmarshal(fields[key], &number) == nil {
			return number.String()
		}
		return ""
	}
	port, err := strconv.Atoi(text("port"))
	if err != nil || port < 1 || port > 65535 || text("add") == "" || text("id") == "" {
		return nil, errors.New("VMess 缺少有效服务器、端口或 UUID")
	}
	aid := 0
	if text("aid") != "" {
		aid, err = strconv.Atoi(text("aid"))
		if err != nil || aid < 0 {
			return nil, errors.New("VMess alterId 无效")
		}
	}
	if header := text("type"); header != "" && header != "none" {
		return nil, errors.New("不支持此 VMess 伪装类型")
	}
	for key := range fields {
		switch key {
		case "v", "ps", "add", "port", "id", "aid", "scy", "net", "type", "host", "path", "tls", "sni", "alpn", "fp":
		default:
			return nil, errors.New("VMess 包含未支持的字段")
		}
	}
	cipher := text("scy")
	if cipher == "" {
		cipher = "auto"
	}
	proxy := map[string]any{"name": text("ps"), "type": "vmess", "server": text("add"), "port": port, "uuid": text("id"), "alterId": aid, "cipher": cipher}
	query := url.Values{"network": {text("net")}, "security": {text("tls")}, "sni": {text("sni")}, "alpn": {text("alpn")}, "fp": {text("fp")}}
	if text("net") == "grpc" {
		query.Set("serviceName", text("path"))
	} else {
		query.Set("path", text("path"))
		query.Set("host", text("host"))
	}
	if err := applyShareTransport(proxy, query); err != nil {
		return nil, err
	}
	return proxy, nil
}

func parseSSRShare(payload string) (map[string]any, error) {
	data, err := decodeShareBase64(payload)
	if err != nil {
		return nil, errors.New("SSR 编码无效")
	}
	authority, parameters, _ := strings.Cut(string(data), "/?")
	fields := strings.Split(authority, ":")
	if len(fields) != 6 {
		return nil, errors.New("SSR 节点格式无效，当前不支持 SSR IPv6 链接")
	}
	port, err := strconv.Atoi(fields[1])
	if err != nil || port < 1 || port > 65535 || fields[0] == "" {
		return nil, errors.New("SSR 服务器或端口无效")
	}
	password, err := decodeShareBase64(fields[5])
	if err != nil || len(password) == 0 {
		return nil, errors.New("SSR 密码编码无效")
	}
	proxy := map[string]any{"type": "ssr", "server": fields[0], "port": port, "protocol": fields[2], "cipher": fields[3], "obfs": fields[4], "password": string(password)}
	query, err := url.ParseQuery(parameters)
	if err != nil {
		return nil, errors.New("SSR 参数编码无效")
	}
	for key, values := range query {
		if len(values) != 1 {
			return nil, errors.New("SSR 参数重复")
		}
		switch key {
		case "remarks", "protoparam", "obfsparam", "group":
		default:
			return nil, errors.New("SSR 包含未支持的参数")
		}
		decoded, err := decodeShareBase64(values[0])
		if err != nil {
			return nil, errors.New("SSR 参数 Base64 无效")
		}
		target := map[string]string{"remarks": "name", "protoparam": "protocol-param", "obfsparam": "obfs-param"}[key]
		if target != "" {
			proxy[target] = string(decoded)
		}
	}
	return proxy, nil
}
