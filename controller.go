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
	if group == "" || name == "" {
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
