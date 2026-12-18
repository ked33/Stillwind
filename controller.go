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
	"time"

	"gopkg.in/yaml.v3"
)

var controllerClient = &http.Client{
	Timeout: 5 * time.Second,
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
	var data struct {
		Proxies map[string]struct {
			Type string
			Now  string
			All  []string
		}
	}
	if err := c.request(ctx, http.MethodGet, "/proxies", "", &data); err != nil {
		return "", err
	}
	names := make([]string, 0, len(data.Proxies))
	for name, group := range data.Proxies {
		if group.All != nil {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "核心当前没有代理组", nil
	}
	var display strings.Builder
	for _, name := range names {
		group := data.Proxies[name]
		fmt.Fprintf(&display, "%s [%s] → %s\n", name, group.Type, group.Now)
		for i, member := range group.All {
			if i == 15 {
				fmt.Fprintf(&display, "… 另有 %d 个成员", len(group.All)-i)
				break
			}
			if i > 0 {
				display.WriteString(" · ")
			}
			display.WriteString(member)
		}
		display.WriteByte('\n')
		if display.Len() > 8192 {
			break
		}
	}
	return strings.TrimSpace(display.String()), nil
}

func (c controller) proxyDelay(ctx context.Context, name, target string) (string, error) {
	if name == "" {
		return "", errors.New("请输入节点名称")
	}
	target = strings.TrimSpace(target)
	if target == "" {
		target = "https://www.gstatic.com/generate_204"
	}
	parsed, err := url.Parse(target)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return "", errors.New("测试地址必须是有效的 HTTP(S) URL")
	}
	query := url.Values{"url": {target}, "timeout": {"3000"}}
	var result struct {
		Delay int
	}
	path := "/proxies/" + url.PathEscape(name) + "/delay?" + query.Encode()
	if err := c.request(ctx, http.MethodGet, path, "", &result); err != nil {
		return "", err
	}
	if result.Delay <= 0 {
		return "", errors.New("核心未返回有效延迟")
	}
	return fmt.Sprintf("%s · %d ms", name, result.Delay), nil
}

type controllerConnections struct {
	UploadTotal   uint64
	DownloadTotal uint64
	Memory        uint64
	Connections   []struct {
		ID string
		Metadata struct {
			Host          string
			DestinationIP string
		}
		Rule string
		Chains []string
	}
}

func (c controller) connections(ctx context.Context) (controllerConnections, error) {
	var result controllerConnections
	err := c.request(ctx, http.MethodGet, "/connections", "", &result)
	return result, err
}

func (c controller) connectionSummary(ctx context.Context) (string, error) {
	result, err := c.connections(ctx)
	if err != nil {
		return "", err
	}
	var display strings.Builder
	fmt.Fprintf(&display, "活动连接 %d · 上传 %d KiB · 下载 %d KiB", len(result.Connections), result.UploadTotal>>10, result.DownloadTotal>>10)
	if result.Memory > 0 {
		fmt.Fprintf(&display, " · 内存 %d KiB", result.Memory>>10)
	}
	for index, connection := range result.Connections {
		if index == 20 {
			fmt.Fprintf(&display, "\n… 另有 %d 条连接", len(result.Connections)-index)
			break
		}
		host := connection.Metadata.Host
		if host == "" {
			host = connection.Metadata.DestinationIP
		}
		fmt.Fprintf(&display, "\n%s · %s · %s", connection.ID, host, connection.Rule)
	}
	return display.String(), nil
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
