package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type nativeEditorField struct {
	Path, Label, Kind string
	Choices           []string
	Min, Max          int
}
type nativeEditorValue struct {
	Enabled bool
	Text    string
}

var nativeEditorSections = []string{"general", "tun", "dns", "sniffer", "advanced", "groups", "rules"}
var nativeEditorLabels = map[string]string{"general": "通用配置", "tun": "TUN 配置", "dns": "DNS 配置", "sniffer": "嗅探配置", "advanced": "高级配置", "groups": "策略组编辑", "rules": "分流规则编辑"}
var nativeEditorFields = map[string][]nativeEditorField{
	"group-options": {
		{Path: "lazy", Label: "惰性健康检查", Kind: "bool"}, {Path: "disable-udp", Label: "禁止 UDP", Kind: "bool"}, {Path: "hidden", Label: "隐藏策略组", Kind: "bool"},
		{Path: "tolerance", Label: "测速容差（毫秒）", Kind: "int", Max: 60000}, {Path: "timeout", Label: "测速超时（毫秒）", Kind: "int", Min: 1, Max: 120000},
		{Path: "strategy", Label: "负载均衡策略", Kind: "enum", Choices: []string{"consistent-hashing", "round-robin", "sticky-sessions"}},
		{Path: "exclude-filter", Label: "排除节点正则", Kind: "text"}, {Path: "exclude-type", Label: "排除协议类型", Kind: "text"}, {Path: "expected-status", Label: "预期 HTTP 状态", Kind: "text"}, {Path: "icon", Label: "策略组图标", Kind: "text"},
	},
	"general": {
		{Path: "mode", Label: "代理模式", Kind: "enum", Choices: []string{"rule", "global", "direct"}},
		{Path: "mixed-port", Label: "混合端口", Kind: "int", Max: 65535}, {Path: "port", Label: "HTTP 端口", Kind: "int", Max: 65535}, {Path: "socks-port", Label: "SOCKS 端口", Kind: "int", Max: 65535},
		{Path: "allow-lan", Label: "允许局域网", Kind: "bool"}, {Path: "bind-address", Label: "监听地址", Kind: "text"}, {Path: "ipv6", Label: "启用 IPv6", Kind: "bool"},
		{Path: "log-level", Label: "日志级别", Kind: "enum", Choices: []string{"debug", "info", "warning", "error", "silent"}},
		{Path: "find-process-mode", Label: "进程匹配", Kind: "enum", Choices: []string{"off", "strict", "always"}},
		{Path: "external-controller", Label: "控制器地址", Kind: "address"}, {Path: "secret", Label: "控制器密钥", Kind: "secret"},
	},
	"tun": {
		{Path: "tun.enable", Label: "启用 TUN", Kind: "bool"}, {Path: "tun.stack", Label: "协议栈", Kind: "enum", Choices: []string{"system", "gvisor", "mixed"}},
		{Path: "tun.device", Label: "网卡名称", Kind: "text"}, {Path: "tun.auto-route", Label: "自动路由", Kind: "bool"}, {Path: "tun.auto-detect-interface", Label: "自动选择出站接口", Kind: "bool"},
		{Path: "tun.strict-route", Label: "严格路由", Kind: "bool"}, {Path: "tun.mtu", Label: "MTU", Kind: "int", Min: 576, Max: 65535},
		{Path: "tun.dns-hijack", Label: "DNS 劫持（每行一项）", Kind: "list"}, {Path: "tun.route-address", Label: "包含路由（每行一项）", Kind: "prefixes"}, {Path: "tun.route-exclude-address", Label: "排除路由（每行一项）", Kind: "prefixes"},
	},
	"dns": {
		{Path: "dns.enable", Label: "启用 DNS", Kind: "bool"}, {Path: "dns.listen", Label: "DNS 监听地址", Kind: "address"}, {Path: "dns.ipv6", Label: "DNS IPv6", Kind: "bool"},
		{Path: "dns.enhanced-mode", Label: "解析模式", Kind: "enum", Choices: []string{"redir-host", "fake-ip"}}, {Path: "dns.fake-ip-range", Label: "Fake IP 网段", Kind: "prefix"},
		{Path: "dns.use-hosts", Label: "使用 hosts", Kind: "bool"}, {Path: "dns.use-system-hosts", Label: "使用系统 hosts", Kind: "bool"}, {Path: "dns.respect-rules", Label: "遵循分流规则", Kind: "bool"},
		{Path: "dns.nameserver", Label: "主要 DNS（每行一项）", Kind: "list"}, {Path: "dns.default-nameserver", Label: "默认 DNS（每行一项）", Kind: "list"}, {Path: "dns.fallback", Label: "备用 DNS（每行一项）", Kind: "list"},
		{Path: "dns.proxy-server-nameserver", Label: "节点域名 DNS（每行一项）", Kind: "list"}, {Path: "dns.direct-nameserver", Label: "直连 DNS（每行一项）", Kind: "list"}, {Path: "dns.fake-ip-filter", Label: "Fake IP 过滤（每行一项）", Kind: "list"},
		{Path: "dns.nameserver-policy", Label: "DNS 分流映射 YAML", Kind: "mapping"},
	},
	"sniffer": {
		{Path: "sniffer.enable", Label: "启用嗅探", Kind: "bool"}, {Path: "sniffer.force-dns-mapping", Label: "强制 DNS 映射", Kind: "bool"}, {Path: "sniffer.parse-pure-ip", Label: "嗅探纯 IP 连接", Kind: "bool"},
		{Path: "sniffer.override-destination", Label: "覆盖目标地址", Kind: "bool"}, {Path: "sniffer.skip-domain", Label: "跳过域名（每行一项）", Kind: "list"},
		{Path: "sniffer.sniff.HTTP.ports", Label: "HTTP 端口（每行一项）", Kind: "list"}, {Path: "sniffer.sniff.TLS.ports", Label: "TLS 端口（每行一项）", Kind: "list"}, {Path: "sniffer.sniff.QUIC.ports", Label: "QUIC 端口（每行一项）", Kind: "list"},
	},
	"advanced": {
		{Path: "tcp-concurrent", Label: "并发 TCP", Kind: "bool"}, {Path: "unified-delay", Label: "统一延迟", Kind: "bool"}, {Path: "geodata-mode", Label: "使用 geodata", Kind: "bool"},
		{Path: "geodata-loader", Label: "GEO 加载器", Kind: "enum", Choices: []string{"standard", "memconservative"}}, {Path: "interface-name", Label: "出站网卡", Kind: "text"}, {Path: "routing-mark", Label: "路由标记", Kind: "int", Max: 2147483647},
		{Path: "global-client-fingerprint", Label: "TLS 指纹", Kind: "text"}, {Path: "keep-alive-interval", Label: "KeepAlive 间隔", Kind: "int", Max: 86400}, {Path: "profile.store-selected", Label: "保存节点选择", Kind: "bool"}, {Path: "profile.store-fake-ip", Label: "保存 Fake IP", Kind: "bool"},
	},
}

func nativeEditorNode(root *yaml.Node, path string) *yaml.Node {
	node := root
	for _, part := range strings.Split(path, ".") {
		if node == nil || node.Kind != yaml.MappingNode {
			return nil
		}
		node = yamlField(node, part)
	}
	return node
}

func nativeEditorRead(root *yaml.Node, section string) map[string]nativeEditorValue {
	values := make(map[string]nativeEditorValue)
	for _, field := range nativeEditorFields[section] {
		node := nativeEditorNode(root, field.Path)
		if node == nil {
			values[field.Path] = nativeEditorValue{}
			continue
		}
		text := node.Value
		if node.Kind == yaml.SequenceNode {
			rows := make([]string, 0, len(node.Content))
			for _, item := range node.Content {
				rows = append(rows, item.Value)
			}
			text = strings.Join(rows, "\n")
		}
		if node.Kind == yaml.MappingNode {
			data, _ := yaml.Marshal(node)
			text = string(data)
		}
		values[field.Path] = nativeEditorValue{true, text}
	}
	return values
}

func nativeEditorParsed(field nativeEditorField, text string) (*yaml.Node, error) {
	if len(text) > 1<<20 {
		return nil, errors.New("字段超过 1 MiB")
	}
	text = strings.TrimSpace(text)
	var value any = text
	switch field.Kind {
	case "bool":
		n, err := strconv.ParseBool(text)
		if err != nil {
			return nil, errors.New("请选择 true 或 false")
		}
		value = n
	case "int":
		n, err := strconv.Atoi(text)
		if err != nil || n < field.Min || n > field.Max {
			return nil, fmt.Errorf("需要 %d–%d 之间的整数", field.Min, field.Max)
		}
		value = n
	case "enum":
		found := false
		for _, choice := range field.Choices {
			if text == choice {
				found = true
			}
		}
		if !found {
			return nil, errors.New("请选择列表中的值")
		}
	case "address":
		host, port, err := net.SplitHostPort(text)
		n, e := strconv.Atoi(port)
		if err != nil || e != nil || host == "" || n < 1 || n > 65535 {
			return nil, errors.New("地址格式应为 IP 或主机名:端口")
		}
	case "prefix":
		if _, err := netip.ParsePrefix(text); err != nil {
			return nil, errors.New("请输入有效网段")
		}
	case "list", "prefixes":
		rows := []string{}
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if field.Kind == "prefixes" {
				if _, err := netip.ParsePrefix(line); err != nil {
					return nil, errors.New("路由必须为 CIDR 网段")
				}
			}
			rows = append(rows, line)
		}
		if len(rows) > 4096 {
			return nil, errors.New("列表超过 4096 项")
		}
		value = rows
	case "mapping":
		var doc yaml.Node
		if yaml.Unmarshal([]byte(text), &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
			return nil, errors.New("请输入 YAML 映射")
		}
		return doc.Content[0], nil
	}
	var result yaml.Node
	if err := result.Encode(value); err != nil {
		return nil, err
	}
	return &result, nil
}

func nativeEditorSet(root *yaml.Node, path string, value *yaml.Node) error {
	parts := strings.Split(path, ".")
	node := root
	for _, part := range parts[:len(parts)-1] {
		child := yamlField(node, part)
		if child == nil {
			if value == nil {
				return nil
			}
			child = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			appendYAMLField(node, part, child)
		}
		if child.Kind != yaml.MappingNode {
			return errors.New("字段父级必须为映射")
		}
		node = child
	}
	key := parts[len(parts)-1]
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value != key {
			continue
		}
		if value == nil {
			node.Content = append(node.Content[:i], node.Content[i+2:]...)
		} else {
			old := node.Content[i+1]
			value.HeadComment, value.LineComment, value.FootComment = old.HeadComment, old.LineComment, old.FootComment
			value.Anchor = old.Anchor
			*old = *value
		}
		return nil
	}
	if value != nil {
		appendYAMLField(node, key, value)
	}
	return nil
}

func nativeEditorApply(root *yaml.Node, section string, values map[string]nativeEditorValue) error {
	fields, ok := nativeEditorFields[section]
	if !ok {
		return errors.New("未知编辑器分区")
	}
	// Parse every field before mutating so a validation error cannot leave half a patch.
	parsed := make(map[string]*yaml.Node)
	for _, field := range fields {
		input, ok := values[field.Path]
		if !ok {
			continue
		}
		if !input.Enabled {
			parsed[field.Path] = nil
			continue
		}
		node, err := nativeEditorParsed(field, input.Text)
		if err != nil {
			return fmt.Errorf("%s：%w", field.Label, err)
		}
		parsed[field.Path] = node
	}
	for _, field := range fields {
		if node, ok := parsed[field.Path]; ok {
			if err := nativeEditorSet(root, field.Path, node); err != nil {
				return err
			}
		}
	}
	return nil
}

func nativeEditorGroup(root *yaml.Node, name, kind, members, providers, target, interval, filter string, remove bool) error {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, ",\r\n") {
		return errors.New("请输入有效的策略组名称")
	}
	groups, err := sequence(root, "proxy-groups")
	if err != nil {
		return err
	}
	index := -1
	for i, group := range groups.Content {
		if field := yamlField(group, "name"); field != nil && field.Value == name {
			index = i
		}
	}
	if remove {
		if index < 0 {
			return errors.New("策略组不存在")
		}
		for _, group := range groups.Content {
			if refs := yamlField(group, "proxies"); refs != nil {
				for _, ref := range refs.Content {
					if ref.Value == name {
						return errors.New("其他策略组仍引用此组")
					}
				}
			}
		}
		if rules := yamlField(root, "rules"); rules != nil {
			for _, rule := range rules.Content {
				parts := strings.Split(rule.Value, ",")
				if len(parts) > 1 {
					policy := parts[len(parts)-1]
					if policy == "no-resolve" && len(parts) > 2 {
						policy = parts[len(parts)-2]
					}
					if policy == name {
						return errors.New("分流规则仍引用此策略组")
					}
				}
			}
		}
		groups.Content = append(groups.Content[:index], groups.Content[index+1:]...)
		return nil
	}
	allowed := map[string]bool{"DIRECT": true, "REJECT": true, "REJECT-DROP": true, "PASS": true, "COMPATIBLE": true}
	if nodes := yamlField(root, "proxies"); nodes != nil {
		for _, node := range nodes.Content {
			if field := yamlField(node, "name"); field != nil {
				allowed[field.Value] = true
			}
		}
	}
	for _, group := range groups.Content {
		if field := yamlField(group, "name"); field != nil {
			allowed[field.Value] = true
		}
	}
	var refs, use []string
	if name == "DIRECT" || name == "REJECT" || name == "REJECT-DROP" || name == "PASS" || name == "COMPATIBLE" {
		return errors.New("策略组名称不能覆盖核心内置策略")
	}
	for _, item := range strings.Split(members, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if item == name || !allowed[item] {
			return fmt.Errorf("非法显式节点引用：%s", item)
		}
		refs = append(refs, item)
	}
	providerMap := yamlField(root, "proxy-providers")
	for _, item := range strings.Split(providers, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if providerMap == nil || yamlField(providerMap, item) == nil {
			return fmt.Errorf("未知节点 Provider：%s", item)
		}
		use = append(use, item)
	}
	if len(refs)+len(use) == 0 {
		return errors.New("策略组需要至少一个成员或 Provider")
	}
	graph := make(map[string][]string)
	for _, group := range groups.Content {
		id := yamlField(group, "name")
		if id == nil {
			continue
		}
		for _, ref := range func() []*yaml.Node {
			node := yamlField(group, "proxies")
			if node == nil {
				return nil
			}
			return node.Content
		}() {
			graph[id.Value] = append(graph[id.Value], ref.Value)
		}
	}
	graph[name] = refs
	colors := make(map[string]int)
	var visit func(string) error
	visit = func(id string) error {
		if colors[id] == 1 {
			return errors.New("策略组引用形成循环")
		}
		if colors[id] == 2 {
			return nil
		}
		colors[id] = 1
		for _, member := range graph[id] {
			if _, ok := graph[member]; ok {
				if err := visit(member); err != nil {
					return err
				}
			}
		}
		colors[id] = 2
		return nil
	}
	if err := visit(name); err != nil {
		return err
	}
	if filter != "" {
		if _, err := regexp.Compile(filter); err != nil {
			return errors.New("节点过滤正则无效")
		}
	}
	settings := map[string]any{"name": name, "type": kind}
	switch kind {
	case "select", "relay":
	case "url-test", "fallback", "load-balance":
		seconds, err := strconv.Atoi(interval)
		if err != nil || seconds < 1 {
			return errors.New("健康检查间隔应为正整数")
		}
		if !strings.HasPrefix(target, "https://") && !strings.HasPrefix(target, "http://") {
			return errors.New("健康检查 URL 应为 HTTP(S)")
		}
		settings["url"], settings["interval"] = target, seconds
	default:
		return errors.New("未知策略组类型")
	}
	if len(refs) > 0 {
		settings["proxies"] = refs
	}
	if len(use) > 0 {
		settings["use"] = use
	}
	if filter != "" {
		settings["filter"] = filter
	}
	var node yaml.Node
	if err := node.Encode(settings); err != nil {
		return err
	}
	if index < 0 {
		groups.Content = append(groups.Content, &node)
	} else {
		old := groups.Content[index]
		for i := 0; i < len(node.Content); i += 2 {
			if err := nativeEditorSet(old, node.Content[i].Value, node.Content[i+1]); err != nil {
				return err
			}
		}
		if len(refs) == 0 {
			nativeEditorSet(old, "proxies", nil)
		}
		if len(use) == 0 {
			nativeEditorSet(old, "use", nil)
		}
	}
	return nil
}

func nativeEditorPolicy(root *yaml.Node, name string) error {
	switch name {
	case "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE":
		return nil
	}
	for _, key := range []string{"proxy-groups", "proxies"} {
		if rows := yamlField(root, key); rows != nil {
			for _, row := range rows.Content {
				if field := yamlField(row, "name"); field != nil && field.Value == name {
					return nil
				}
			}
		}
	}
	return errors.New("目标策略未在配置中定义")
}
