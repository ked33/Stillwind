package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"
)

var controllerClient = &http.Client{
	Timeout:   5 * time.Second,
	Transport: &http.Transport{MaxIdleConns: 2, IdleConnTimeout: 30 * time.Second},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type controller struct {
	address string
	secret  string
}

func loadController(path string) (controller, error) {
	if path == "" {
		return controller{}, errors.New("请先启动已导入的配置")
	}
	file, err := os.Open(path)
	if err != nil {
		return controller{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxProfileBytes+1))
	if err != nil {
		return controller{}, err
	}
	if len(data) > maxProfileBytes {
		return controller{}, errors.New("配置超过 8 MiB")
	}
	return loadControllerBytes(data)
}

func loadControllerBytes(data []byte) (controller, error) {
	var settings struct {
		Address string `yaml:"external-controller"`
		Secret  string `yaml:"secret"`
	}
	if err := yaml.Unmarshal(data, &settings); err != nil {
		return controller{}, errors.New("无法读取 Mihomo 控制器配置")
	}
	host, port, err := net.SplitHostPort(settings.Address)
	portNumber, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || portNumber == 0 {
		return controller{}, errors.New("请在配置中设置 external-controller，例如 127.0.0.1:9090")
	}
	switch host {
	case "", "0.0.0.0", "localhost":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return controller{}, errors.New("仅支持连接本机 Mihomo 控制器")
	}
	return controller{address: "http://" + net.JoinHostPort(host, port), secret: settings.Secret}, nil
}

func (c controller) request(ctx context.Context, method, path, payload string, result any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.address+path, strings.NewReader(payload))
	if err != nil {
		return err
	}
	if payload != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := controllerClient.Do(req)
	if err != nil {
		return errors.New("无法连接本机 Mihomo 控制器")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Mihomo 控制器返回 HTTP %d", resp.StatusCode)
	}
	if result == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(result); err != nil {
		return errors.New("无法读取 Mihomo 控制器响应")
	}
	return nil
}

func (c controller) version(ctx context.Context) (string, error) {
	var result struct {
		Version string `json:"version"`
	}
	if err := c.request(ctx, http.MethodGet, "/version", "", &result); err != nil {
		return "", err
	}
	if result.Version == "" {
		return "", errors.New("Mihomo 未返回核心版本")
	}
	return result.Version, nil
}

func (c controller) updateGEO(ctx context.Context) error {
	return c.request(ctx, http.MethodPost, "/configs/geo", "", nil)
}

func (c controller) patchPorts(ctx context.Context, httpPort, socksPort, mixedPort, lan string) error {
	settings := make(map[string]any, 4)
	for _, port := range []struct{ key, label, value string }{
		{"port", "HTTP", httpPort},
		{"socks-port", "SOCKS", socksPort},
		{"mixed-port", "混合", mixedPort},
	} {
		value := strings.TrimSpace(port.value)
		if value == "" {
			continue
		}
		number, err := strconv.ParseUint(value, 10, 16)
		if err != nil {
			return fmt.Errorf("%s 端口必须在 0 到 65535 之间", port.label)
		}
		settings[port.key] = number
	}
	switch strings.TrimSpace(lan) {
	case "true":
		settings["allow-lan"] = true
	case "false":
		settings["allow-lan"] = false
	case "":
	default:
		return errors.New("局域网访问请输入 true 或 false")
	}
	if len(settings) == 0 {
		return errors.New("请至少填写一项运行时设置")
	}
	body, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return c.request(ctx, http.MethodPatch, "/configs", string(body), nil)
}

func (c controller) patchNetwork(ctx context.Context, outbound, device, stack string) error {
	outbound, device, stack = strings.TrimSpace(outbound), strings.TrimSpace(device), strings.ToLower(strings.TrimSpace(stack))
	settings := make(map[string]any, 2)
	if outbound != "" {
		if outbound == "auto" {
			outbound = ""
		}
		settings["interface-name"] = outbound
	}
	if device != "" || stack != "" {
		switch stack {
		case "", "system", "gvisor", "mixed":
		default:
			return errors.New("TUN 堆栈请输入 system、gvisor 或 mixed")
		}
		var current struct {
			TUN *struct {
				Enable bool   `json:"enable"`
				Device string `json:"device"`
				Stack  string `json:"stack"`
			} `json:"tun"`
		}
		if err := c.request(ctx, http.MethodGet, "/configs", "", &current); err != nil {
			return err
		}
		if current.TUN == nil {
			return errors.New("Mihomo 未返回当前 TUN 设置")
		}
		if device != "" {
			current.TUN.Device = device
		}
		if stack != "" {
			current.TUN.Stack = stack
		}
		settings["tun"] = current.TUN
	}
	if len(settings) == 0 {
		return errors.New("请至少填写一项运行时网络设置")
	}
	body, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return c.request(ctx, http.MethodPatch, "/configs", string(body), nil)
}

func (c controller) setMode(ctx context.Context, mode string) error {
	switch mode {
	case "rule", "global", "direct":
		return c.request(ctx, http.MethodPatch, "/configs", `{"mode":"`+mode+`"}`, nil)
	default:
		return errors.New("无效的 Mihomo 模式")
	}
}

func (c controller) selectProxy(ctx context.Context, group, name string) error {
	if group == "" || group == "." || group == ".." || name == "" {
		return errors.New("请输入代理组和节点名称")
	}
	body, err := json.Marshal(struct {
		Name string `json:"name"`
	}{name})
	if err != nil {
		return err
	}
	return c.request(ctx, http.MethodPut, "/proxies/"+url.PathEscape(group), string(body), nil)
}

func (c controller) groups(ctx context.Context) (string, error) {
	return c.groupView(ctx, "", 1, false)
}

func (c controller) groupView(ctx context.Context, filter string, columns int, compact bool) (string, error) {
	if columns < 1 || columns > 6 {
		return "", errors.New("代理组列数应为 1–6")
	}
	var data struct {
		Proxies map[string]struct {
			Type, Now, ProviderName string
			All                     []string
		}
	}
	if err := c.request(ctx, http.MethodGet, "/proxies", "", &data); err != nil {
		return "", err
	}
	filter = strings.ToLower(strings.TrimSpace(filter))
	var names []string
	for name, group := range data.Proxies {
		if group.All != nil && strings.Contains(strings.ToLower(name), filter) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "没有匹配的代理组", nil
	}
	var display strings.Builder
	for _, name := range names {
		group := data.Proxies[name]
		fmt.Fprintf(&display, "%s [%s] → %s（%d）", name, group.Type, group.Now, len(group.All))
		if !compact {
			for i, member := range group.All {
				if display.Len() > 32768 {
					return display.String() + "\n… 请按代理组名称筛选", nil
				}
				if i%columns == 0 {
					display.WriteByte('\n')
				} else {
					display.WriteString("   │   ")
				}
				info := data.Proxies[member]
				display.WriteString(member)
				if info.Type != "" {
					fmt.Fprintf(&display, " [%s]", info.Type)
				}
				if info.All != nil {
					display.WriteString(" → " + info.Now)
				}
				if info.ProviderName != "" {
					display.WriteString(" · " + info.ProviderName)
				}
			}
		}
		display.WriteByte('\n')
		if display.Len() > 32768 {
			break
		}
	}
	return strings.TrimSpace(display.String()), nil
}

func (c controller) providers(ctx context.Context, kind, update string) (string, error) {
	if kind != "proxies" && kind != "rules" {
		return "", errors.New("请选择节点或规则 Provider")
	}
	path := "/providers/" + kind
	if update != "" {
		if update == "." || update == ".." || strings.ContainsAny(update, "/\\?#%") {
			return "", errors.New("无效的 Provider 名称")
		}
		if err := c.request(ctx, http.MethodPut, path+"/"+url.PathEscape(update), "", nil); err != nil {
			return "", err
		}
	}
	var data struct {
		Providers map[string]struct {
			VehicleType, UpdatedAt, Behavior string
			RuleCount                        int
			Proxies                          []json.RawMessage
		}
	}
	if err := c.request(ctx, http.MethodGet, path, "", &data); err != nil {
		return "", err
	}
	var lines []string
	for name, provider := range data.Providers {
		count := provider.RuleCount
		if kind == "proxies" {
			count = len(provider.Proxies)
		}
		lines = append(lines, fmt.Sprintf("%s · %s %s · %d 项 · %s", name, provider.VehicleType, provider.Behavior, count, provider.UpdatedAt))
	}
	sort.Strings(lines)
	if len(lines) == 0 {
		return "当前没有 Provider", nil
	}
	return strings.Join(lines, "\n"), nil
}

func delayQuery(target string, timeout int) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		target = "https://www.gstatic.com/generate_204"
	}
	parsed, err := url.Parse(target)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return "", errors.New("测试地址必须是有效的 HTTP(S) URL")
	}
	query := url.Values{"url": {target}, "timeout": {strconv.Itoa(timeout)}}
	return query.Encode(), nil
}

func (c controller) nodeDelay(ctx context.Context, name, query string) (int, error) {
	if name == "" || name == "." || name == ".." {
		return 0, errors.New("请输入有效的节点名称")
	}
	var result struct{ Delay int }
	path := "/proxies/" + url.PathEscape(name) + "/delay?" + query
	if err := c.request(ctx, http.MethodGet, path, "", &result); err != nil {
		return 0, err
	}
	if result.Delay <= 0 {
		return 0, errors.New("核心未返回有效延迟")
	}
	return result.Delay, nil
}

func (c controller) proxyDelay(ctx context.Context, name, target string) (string, error) {
	return c.timedDelay(ctx, name, target, 3000)
}

func (c controller) timedDelay(ctx context.Context, name, target string, timeout int) (string, error) {
	if timeout < 100 || timeout > 4500 {
		return "", errors.New("测速超时应为 100–4500 毫秒")
	}
	query, err := delayQuery(target, timeout)
	if err != nil {
		return "", err
	}
	delay, err := c.nodeDelay(ctx, name, query)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s · %d ms", name, delay), nil
}

func (c controller) groupDelays(ctx context.Context, group, target string, timeout, parallel int, hideUnavailable bool) (string, error) {
	if group == "" || group == "." || group == ".." {
		return "", errors.New("请输入有效的代理组名称")
	}
	if timeout < 100 || timeout > 4500 || parallel < 1 || parallel > 8 {
		return "", errors.New("单节点超时应为 100–4500 毫秒，并发数应为 1–8")
	}
	query, err := delayQuery(target, timeout)
	if err != nil {
		return "", err
	}
	var members struct{ All []string }
	if err := c.request(ctx, http.MethodGet, "/proxies/"+url.PathEscape(group), "", &members); err != nil {
		return "", err
	}
	if len(members.All) == 0 {
		return "", errors.New("代理组没有可测速的成员")
	}
	type delayResult struct {
		name  string
		delay int
	}
	results := make([]delayResult, len(members.All))
	var next atomic.Int64
	var workers sync.WaitGroup
	for range min(parallel, len(members.All)) {
		workers.Go(func() {
			for ctx.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= len(members.All) {
					return
				}
				name := members.All[i]
				delay, err := c.nodeDelay(ctx, name, query)
				if err != nil && ctx.Err() != nil {
					return
				}
				results[i] = delayResult{name: name, delay: delay}
			}
		})
	}
	workers.Wait()
	sort.SliceStable(results, func(i, j int) bool {
		return results[i].delay > 0 && (results[j].delay == 0 || results[i].delay < results[j].delay)
	})
	var text strings.Builder
	completed, available := 0, 0
	for _, result := range results {
		if result.name == "" {
			continue
		}
		completed++
		if result.delay > 0 {
			available++
		}
		if (result.delay == 0 && hideUnavailable) || text.Len()+len(result.name) > 8192 {
			continue
		}
		if result.delay == 0 {
			fmt.Fprintf(&text, "\n%s · 不可用", result.name)
		} else {
			fmt.Fprintf(&text, "\n%s · %d ms", result.name, result.delay)
		}
	}
	return fmt.Sprintf("%d/%d 已测 · %d 可用%s", completed, len(results), available, text.String()), nil
}

type controllerConnection struct {
	ID       string
	Metadata struct {
		Host            string
		SniffHost       string
		SourceIP        string
		SourcePort      string
		DestinationIP   string
		DestinationPort string
		Process         string
		ProcessPath     string
		Type            string
		Network         string
	}
	Rule        string
	RulePayload string
	Chains      []string
	Upload      uint64
	Download    uint64
}

type controllerConnections struct {
	UploadTotal   uint64
	DownloadTotal uint64
	Memory        uint64
	Connections   []controllerConnection
}

func (c controller) connections(ctx context.Context) (controllerConnections, error) {
	var result controllerConnections
	err := c.request(ctx, http.MethodGet, "/connections", "", &result)
	return result, err
}

func (c controller) connectionSummary(ctx context.Context, query, order string) (string, error) {
	result, err := c.connections(ctx)
	if err != nil {
		return "", err
	}
	return result.render(query, order, "", false)
}

func (result controllerConnections) render(query, order, fields string, closed bool) (string, error) {
	order = strings.ToLower(strings.TrimSpace(order))
	switch order {
	case "", "upload", "download":
	default:
		return "", errors.New("连接排序请输入 upload 或 download，留空使用核心顺序")
	}
	columns := strings.Fields(strings.ReplaceAll(fields, ",", " "))
	if len(columns) == 0 {
		columns = []string{"id", "host", "rule"}
	}
	for _, key := range columns {
		switch key {
		case "id", "host", "rule", "process", "ip", "network", "chain", "upload", "download":
		default:
			return "", fmt.Errorf("未知连接列 %q", key)
		}
	}
	var display strings.Builder
	if closed {
		fmt.Fprintf(&display, "已关闭连接 %d", len(result.Connections))
	} else {
		fmt.Fprintf(&display, "活动连接 %d · 上传 %d KiB · 下载 %d KiB", len(result.Connections), result.UploadTotal>>10, result.DownloadTotal>>10)
	}
	if result.Memory > 0 {
		fmt.Fprintf(&display, " · 内存 %d KiB", result.Memory>>10)
	}
	if order != "" {
		result.Connections = slices.Clone(result.Connections)
		sort.SliceStable(result.Connections, func(i, j int) bool {
			left, right := result.Connections[i], result.Connections[j]
			if order == "upload" {
				return left.Upload > right.Upload
			}
			return left.Download > right.Download
		})
	}
	query = strings.ToLower(strings.TrimSpace(query))
	matches := 0
	for _, connection := range result.Connections {
		metadata := connection.Metadata
		if query != "" && !slices.ContainsFunc([]string{
			connection.ID, metadata.Host, metadata.SniffHost, metadata.DestinationIP,
			metadata.SourceIP, metadata.Process, metadata.ProcessPath, connection.Rule,
			connection.RulePayload, strings.Join(connection.Chains, " "),
		}, func(value string) bool {
			return strings.Contains(strings.ToLower(value), query)
		}) {
			continue
		}
		matches++
		if matches > 20 {
			continue
		}
		host := metadata.Host
		if host == "" {
			host = metadata.DestinationIP
		}
		values := map[string]string{
			"id": connection.ID, "host": host, "rule": connection.Rule,
			"process": metadata.Process, "ip": metadata.DestinationIP, "network": metadata.Network,
			"chain":  strings.Join(connection.Chains, " → "),
			"upload": strconv.FormatUint(connection.Upload, 10), "download": strconv.FormatUint(connection.Download, 10),
		}
		display.WriteByte('\n')
		for i, key := range columns {
			if i > 0 {
				display.WriteString(" · ")
			}
			display.WriteString(values[key])
		}
	}
	if matches > 20 {
		fmt.Fprintf(&display, "\n… 另有 %d 条匹配连接", matches-20)
	} else if matches == 0 && query != "" {
		display.WriteString("\n没有匹配的连接")
	}
	return display.String(), nil
}

func (c controller) connectionDetails(ctx context.Context, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", errors.New("请输入连接 ID")
	}
	result, err := c.connections(ctx)
	if err != nil {
		return "", err
	}
	return result.details(id)
}

func (result controllerConnections) details(id string) (string, error) {
	for _, connection := range result.Connections {
		if connection.ID != id {
			continue
		}
		meta := connection.Metadata
		return fmt.Sprintf("%s\n主机 %s · 嗅探域名 %s\n来源 %s · 目标 %s\n进程 %s · %s\n入站 %s · %s\n规则 %s %s\n代理链 %s\n上传 %d B · 下载 %d B",
			id, meta.Host, meta.SniffHost, net.JoinHostPort(meta.SourceIP, meta.SourcePort),
			net.JoinHostPort(meta.DestinationIP, meta.DestinationPort), meta.Process, meta.ProcessPath,
			meta.Type, meta.Network, connection.Rule, connection.RulePayload,
			strings.Join(connection.Chains, " → "), connection.Upload, connection.Download), nil
	}
	return "", errors.New("此连接已关闭或 ID 不存在")
}

func (c controller) closeConnection(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" || strings.ContainsAny(id, "/\\?#%") || id == "." || id == ".." {
		return errors.New("请输入有效的连接 ID")
	}
	return c.request(ctx, http.MethodDelete, "/connections/"+url.PathEscape(id), "", nil)
}

func (c controller) resetProxySelection(ctx context.Context, group string) error {
	if group == "" || group == "." || group == ".." {
		return errors.New("请输入代理组名称")
	}
	return c.request(ctx, http.MethodDelete, "/proxies/"+url.PathEscape(group), "", nil)
}

func (c controller) closeAllConnections(ctx context.Context) error {
	return c.request(ctx, http.MethodDelete, "/connections", "", nil)
}

func (c controller) closeGroupConnections(ctx context.Context, group string) error {
	result, err := c.connections(ctx)
	if err != nil {
		return err
	}
	for _, connection := range result.Connections {
		if slices.Contains(connection.Chains, group) {
			if err := c.closeConnection(ctx, connection.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

type connectionMonitor struct {
	current  controllerConnections
	closed   []controllerConnection
	at       time.Time
	up, down []float64
}

func (m *connectionMonitor) sample(next controllerConnections, now time.Time) {
	if !m.at.IsZero() && !now.After(m.at) {
		return
	}
	if !m.at.IsZero() && (next.UploadTotal < m.current.UploadTotal || next.DownloadTotal < m.current.DownloadTotal) {
		*m = connectionMonitor{}
	}
	if !m.at.IsZero() {
		seconds := now.Sub(m.at).Seconds()
		appendRate := func(history []float64, delta uint64) []float64 {
			if len(history) == 60 {
				copy(history, history[1:])
				history = history[:59]
			}
			return append(history, float64(delta)/seconds/1024)
		}
		m.up = appendRate(m.up, next.UploadTotal-m.current.UploadTotal)
		m.down = appendRate(m.down, next.DownloadTotal-m.current.DownloadTotal)
		active := make(map[string]struct{}, len(next.Connections))
		for _, c := range next.Connections {
			active[c.ID] = struct{}{}
		}
		for _, c := range m.current.Connections {
			if _, ok := active[c.ID]; ok || c.ID == "" {
				continue
			}
			if len(m.closed) == 200 {
				copy(m.closed, m.closed[1:])
				m.closed = m.closed[:199]
			}
			m.closed = append(m.closed, c)
		}
	}
	m.at, m.current = now, next
}

func (m *connectionMonitor) history() controllerConnections {
	rows := slices.Clone(m.closed)
	slices.Reverse(rows)
	return controllerConnections{Connections: rows}
}

func (m *connectionMonitor) rates() string {
	if len(m.up) == 0 {
		return "等待下一次流量采样"
	}
	peak := max(slices.Max(m.up), slices.Max(m.down), 1)
	line := func(data []float64) string {
		const levels = "▁▂▃▄▅▆▇█"
		var out strings.Builder
		for _, rate := range data {
			out.WriteRune([]rune(levels)[int(rate/peak*7)])
		}
		return fmt.Sprintf("%.1f KiB/s %s", data[len(data)-1], out.String())
	}
	return "↑ " + line(m.up) + "\n↓ " + line(m.down)
}

func filterCoreLogs(text, keyword, level string) string {
	keyword = strings.ToLower(strings.TrimSpace(keyword))
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "warn" {
		level = "warning"
	}
	if keyword == "" && level == "" {
		return text
	}
	var out strings.Builder
	for _, line := range strings.Split(text, "\n") {
		lower := strings.ToLower(line)
		if !strings.Contains(lower, keyword) {
			continue
		}
		if level != "" && !strings.Contains(lower, "level="+level) && !strings.Contains(lower, "["+level+"]") &&
			!(level == "warning" && (strings.Contains(lower, "[warn]") || strings.Contains(lower, "level=warn"))) {
			continue
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return strings.TrimSuffix(out.String(), "\n")
}
