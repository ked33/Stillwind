package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const maxProfileBytes = 8 << 20

var profileClient = nativeHTTPClient(30 * time.Second)

func importProfile(ctx context.Context, source, script, subscribeScript string) (string, error) {
	return fetchProfile(ctx, source, script, subscribeScript, subscriptionOptions{}, nil)
}

type subscriptionOptions struct {
	UserAgent     string
	Method        string
	Timeout       int
	Direct        bool
	ProxyURL      string
	Headers       map[string]string
	Body          string
	UsageOverride string
}

func parseSubscriptionOptions(value string) (subscriptionOptions, error) {
	var options subscriptionOptions
	if strings.TrimSpace(value) == "" {
		return options, nil
	}
	raw := strings.TrimSpace(value)
	if raw[0] != '{' || !json.Valid([]byte(raw)) {
		return subscriptionOptions{}, errors.New("订阅请求参数必须为 JSON 对象")
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&options); err != nil {
		return subscriptionOptions{}, errors.New("订阅请求参数包含未知字段或字段类型错误")
	}
	return options, nil
}

type subscriptionStats struct {
	Upload, Download, Total uint64
	Expire, Updated         int64
	Nodes                   int
	Website                 string
}

func parseUsage(header string) subscriptionStats {
	var stats subscriptionStats
	for _, part := range strings.Split(header, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 63)
		if !ok || err != nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "upload":
			stats.Upload = n
		case "download":
			stats.Download = n
		case "total":
			stats.Total = n
		case "expire":
			stats.Expire = int64(n)
		}
	}
	return stats
}

var directSubscriptions = &http.Transport{MaxIdleConns: 2, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second}

func (options subscriptionOptions) download(ctx context.Context, source string) (*http.Response, error) {
	method := strings.ToUpper(strings.TrimSpace(options.Method))
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodPost {
		return nil, errors.New("订阅仅支持 GET / POST")
	}
	if method == http.MethodGet && options.Body != "" {
		return nil, errors.New("请求正文仅适用于 POST")
	}
	if options.Timeout < 0 || options.Timeout > 45 {
		return nil, errors.New("订阅超时应为 1–45 秒，0 使用默认值")
	}
	req, err := http.NewRequestWithContext(ctx, method, source, strings.NewReader(options.Body))
	if err != nil {
		return nil, errors.New("订阅 URL 无效")
	}
	for name, value := range options.Headers {
		if strings.ContainsAny(name+value, "\r\n") || strings.TrimSpace(name) == "" {
			return nil, errors.New("订阅请求头格式无效")
		}
		req.Header.Set(name, value)
	}
	if options.UserAgent != "" {
		req.Header.Set("User-Agent", options.UserAgent)
	}
	client := *profileClient
	if options.Timeout != 0 {
		client.Timeout = time.Duration(options.Timeout) * time.Second
	}
	proxyURL := strings.TrimSpace(options.ProxyURL)
	if proxyURL != "" {
		if options.Direct {
			return nil, errors.New("Direct 与 ProxyURL 不能同时使用")
		}
		proxy, err := url.Parse(proxyURL)
		if err != nil || proxy.Hostname() == "" || proxy.Path != "" && proxy.Path != "/" ||
			proxy.RawQuery != "" || proxy.Fragment != "" {
			return nil, errors.New("订阅代理 URL 无效")
		}
		switch proxy.Scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			return nil, errors.New("订阅代理仅支持 HTTP、HTTPS 或 SOCKS5")
		}
		transport := directSubscriptions.Clone()
		transport.Proxy = http.ProxyURL(proxy)
		transport.DisableKeepAlives = true
		client.Transport = transport
	} else if options.Direct {
		client.Transport = directSubscriptions
	}
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("重定向次数过多")
		}
		if next.URL.Scheme != via[0].URL.Scheme || !strings.EqualFold(next.URL.Host, via[0].URL.Host) {
			if len(options.Headers) != 0 || options.Body != "" || via[0].URL.Scheme == "https" && next.URL.Scheme != "https" {
				return http.ErrUseLastResponse
			}
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("订阅下载失败，请检查地址、请求参数和超时设置")
	}
	return resp, nil
}

func fetchProfile(ctx context.Context, source, script, subscribeScript string, options subscriptionOptions, stats *subscriptionStats) (string, error) {
	var usage subscriptionStats
	source = strings.TrimSpace(source)
	if source == "" {
		return "", errors.New("请输入配置文件路径或订阅 URL")
	}
	var reader io.ReadCloser
	var path string
	link, err := url.Parse(source)
	subscribeScript = strings.TrimSpace(subscribeScript)
	remote := err == nil && (link.Scheme == "https" || link.Scheme == "http")
	if remote {
		resp, err := options.download(ctx, source)
		if err != nil {
			return "", err
		}
		usageHeader := resp.Header.Get("Subscription-Userinfo")
		if options.UsageOverride != "" {
			usageHeader = options.UsageOverride
		}
		usage = parseUsage(usageHeader)
		website := strings.TrimSpace(resp.Header.Get("Profile-Web-Page-Url"))
		if link, err := url.Parse(website); err == nil && link.User == nil &&
			(link.Scheme == "https" || link.Scheme == "http") && link.Hostname() != "" {
			usage.Website = link.String()
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return "", fmt.Errorf("订阅服务器返回 HTTP %d", resp.StatusCode)
		}
		reader = resp.Body
	} else {
		if subscribeScript != "" {
			return "", errors.New("onSubscribe 仅用于 HTTP(S) 订阅")
		}
		path, err = filepath.Abs(source)
		if err != nil {
			return "", err
		}
		file, err := os.Open(path)
		if err != nil {
			return "", err
		}
		reader = file
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxProfileBytes+1))
	if err != nil {
		return "", errors.New("读取配置失败")
	}
	if err := validateProfileYAML(data); err != nil {
		converted, conversionErr := convertShareLinks(string(data))
		if conversionErr != nil {
			return "", err
		}
		data = converted
	}
	metadata := map[string]any{"url": source, "path": path, "type": "Mihomo", "subscription": remote}
	if supplied, ok := ctx.Value(pluginHookMetadataKey{}).(map[string]any); ok {
		for key, value := range supplied {
			metadata[key] = value
		}
	}
	ctx = withPluginHookMetadata(ctx, metadata)
	store, err := openPluginLibrary()
	if err != nil {
		return "", err
	}
	if remote {
		data, _, err = store.transformProfile(ctx, data, true)
		if err != nil {
			return "", err
		}
	}
	if subscribeScript != "" {
		data, err = processSubscription(ctx, subscribeScript, data)
		if err != nil {
			return "", err
		}
	}
	data, transformed, err := store.transformProfile(ctx, data, false)
	if err != nil {
		return "", err
	}
	script = strings.TrimSpace(script)
	if script != "" {
		data, err = generateProfile(ctx, script, data)
		if err != nil {
			return "", err
		}
	} else if path != "" && !transformed {
		return path, nil
	}
	var dir string
	if path != "" {
		dir = filepath.Dir(path)
	} else {
		base, err := stillwindDataDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(base, "profiles")
	}
	path, err = writeProfile(dir, data)
	if err == nil && stats != nil {
		usage.Updated = time.Now().Unix()
		if doc, parseErr := parseProfileYAML(data); parseErr == nil {
			if nodes := yamlField(doc.Content[0], "proxies"); nodes != nil && nodes.Kind == yaml.SequenceNode {
				usage.Nodes = len(nodes.Content)
			}
		}
		*stats = usage
	}
	return path, err
}

func parseProfileYAML(data []byte) (*yaml.Node, error) {
	if len(data) > maxProfileBytes {
		return nil, errors.New("配置超过 8 MiB")
	}
	var fields yaml.Node
	if err := yaml.Unmarshal(data, &fields); err != nil || len(fields.Content) != 1 || fields.Content[0].Kind != yaml.MappingNode || len(fields.Content[0].Content) == 0 {
		return nil, errors.New("需要非空的 Mihomo YAML 配置")
	}
	return &fields, nil
}

func validateProfileYAML(data []byte) error {
	_, err := parseProfileYAML(data)
	return err
}

func writeProfile(dir string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, "stillwind-*.yaml")
	if err != nil {
		return "", err
	}
	_, writeErr := file.Write(data)
	err = errors.Join(writeErr, file.Close())
	if err != nil {
		os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

func exportProfile(path, destination string) error {
	if path == "" {
		return errors.New("请先选中配置")
	}
	destination = strings.TrimSpace(destination)
	if !filepath.IsAbs(destination) {
		return errors.New("请输入导出文件的绝对路径")
	}
	source, err := os.Open(path)
	if err != nil {
		return err
	}
	defer source.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return errors.New("导出位置已有文件，请换一个文件名")
	}
	if err != nil {
		return err
	}
	size, copyErr := io.Copy(output, io.LimitReader(source, maxProfileBytes+1))
	closeErr := output.Close()
	if size > maxProfileBytes {
		copyErr = errors.Join(copyErr, errors.New("配置超过 8 MiB"))
	}
	if err := errors.Join(copyErr, closeErr); err != nil {
		return errors.Join(err, os.Remove(destination))
	}
	return nil
}

func readProfileBytes(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxProfileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxProfileBytes {
		return nil, errors.New("配置超过 8 MiB")
	}
	return data, nil
}
