package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

type nativeSettings struct {
	Appearance      string
	PrimaryColor    string
	SecondaryColor  string
	Font            string
	FontScale       float32
	Language        string
	RequestProxyURL string
	RequestDirect   bool
	UserAgent       string
	DownloadMirror  string
}

var nativeSettingsState atomic.Pointer[nativeSettings]

func nativeSettingsPath() (string, error) {
	dir, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "native-settings.json"), nil
}

func defaultNativeSettings() nativeSettings {
	return nativeSettings{Appearance: "system", Language: "zh-CN"}
}

func parseNativeSettings(text string) (nativeSettings, error) {
	settings := defaultNativeSettings()
	text = strings.TrimSpace(text)
	if len(text) > 64<<10 || text == "" || text[0] != '{' {
		return settings, errors.New("原生设置必须是 64 KiB 以内的 JSON 对象")
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&settings); err != nil {
		return settings, errors.New("原生设置包含未知字段或字段类型无效")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return settings, errors.New("原生设置只能包含一个 JSON 对象")
	}
	settings.Appearance = strings.ToLower(strings.TrimSpace(settings.Appearance))
	if settings.Appearance == "" {
		settings.Appearance = "system"
	}
	switch settings.Appearance {
	case "system", "light", "dark":
	default:
		return settings, errors.New("主题应为 system、light 或 dark")
	}
	for _, color := range []string{settings.PrimaryColor, settings.SecondaryColor} {
		if color == "" {
			continue
		}
		if len(color) != 7 || color[0] != '#' {
			return settings, errors.New("主辅色应为 #RRGGBB")
		}
		if _, err := hex.DecodeString(color[1:]); err != nil {
			return settings, errors.New("主辅色应为 #RRGGBB")
		}
	}
	settings.Font = strings.TrimSpace(settings.Font)
	if !utf8.ValidString(settings.Font) || utf8.RuneCountInString(settings.Font) > 200 || strings.ContainsAny(settings.Font, "\x00\r\n") {
		return settings, errors.New("字体名称无效或超过 200 字")
	}
	if settings.FontScale != 0 && (settings.FontScale < .5 || settings.FontScale > 3) {
		return settings, errors.New("字体缩放应为 0.5–3，0 跟随系统")
	}
	settings.Language = normalizeNativeLocaleCode(settings.Language)
	if settings.Language == "" {
		settings.Language = "zh-CN"
	}
	if !validNativeLocaleCode(settings.Language) {
		return settings, errors.New("语言代码无效")
	}
	settings.RequestProxyURL = strings.TrimSpace(settings.RequestProxyURL)
	if settings.RequestProxyURL != "" {
		if settings.RequestDirect {
			return settings, errors.New("RequestDirect 和 RequestProxyURL 不能同时使用")
		}
		proxy, err := url.Parse(settings.RequestProxyURL)
		if err != nil || proxy.Hostname() == "" || proxy.Path != "" && proxy.Path != "/" || proxy.RawQuery != "" || proxy.Fragment != "" {
			return settings, errors.New("全局请求代理地址无效")
		}
		switch proxy.Scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			return settings, errors.New("全局请求代理仅支持 HTTP、HTTPS 或 SOCKS5")
		}
	}
	if !utf8.ValidString(settings.UserAgent) || len(settings.UserAgent) > 1024 || strings.ContainsAny(settings.UserAgent, "\x00\r\n") {
		return settings, errors.New("User-Agent 无效或超过 1024 字节")
	}
	settings.DownloadMirror = strings.TrimSpace(settings.DownloadMirror)
	if settings.DownloadMirror != "" {
		mirror, err := url.Parse(settings.DownloadMirror)
		if err != nil || mirror.Scheme != "https" || mirror.Hostname() == "" || mirror.User != nil || mirror.RawQuery != "" || mirror.Fragment != "" {
			return settings, errors.New("下载镜像需要不含凭证、查询参数和片段的 HTTPS 前缀")
		}
		settings.DownloadMirror = strings.TrimRight(settings.DownloadMirror, "/") + "/"
	}
	return settings, nil
}

func readNativeSettings() (nativeSettings, error) {
	settings := defaultNativeSettings()
	path, err := nativeSettingsPath()
	if err != nil {
		return settings, err
	}
	file, err := os.Open(path)
	if err == nil {
		defer file.Close()
		data, readErr := io.ReadAll(io.LimitReader(file, (64<<10)+1))
		if readErr != nil {
			return settings, readErr
		}
		settings, err = parseNativeSettings(string(data))
	} else if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return settings, err
	}
	nativeSettingsState.Store(&settings)
	return settings, loadNativeLocale(settings.Language)
}

func configureNativeSettings(text string) (nativeSettings, error) {
	settings, err := parseNativeSettings(text)
	if err != nil {
		return settings, err
	}
	locale, err := readNativeLocale(settings.Language)
	if err != nil {
		return settings, err
	}
	path, err := nativeSettingsPath()
	if err != nil {
		return settings, err
	}
	if err := writeJSON(path, settings); err != nil {
		return settings, err
	}
	nativeSettingsState.Store(&settings)
	nativeLocaleState.Store(&locale)
	return settings, nil
}

func currentNativeSettings() nativeSettings {
	if settings := nativeSettingsState.Load(); settings != nil {
		return *settings
	}
	return defaultNativeSettings()
}

func nativeSettingsJSON() string {
	data, _ := json.MarshalIndent(currentNativeSettings(), "", "  ")
	return string(data)
}

// Every new request sees current preferences. Explicit request User-Agent and
// per-subscription transport overrides retain their own behavior.
func nativeHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &http.Client{Timeout: timeout, Transport: &nativeHTTPTransport{config: currentNativeSettings}}
}

type nativeHTTPTransport struct {
	config    func() nativeSettings
	mu        sync.Mutex
	transport *http.Transport
	proxyKey  string
	base      http.RoundTripper // Used by service tests to inspect requests without a network.
}

func (transport *nativeHTTPTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	settings := transport.config()
	clone := request.Clone(request.Context())
	if clone.Header == nil {
		clone.Header = make(http.Header)
	}
	if _, explicit := clone.Header["User-Agent"]; !explicit {
		userAgent := settings.UserAgent
		if userAgent == "" {
			userAgent = "Stillwind"
		}
		clone.Header.Set("User-Agent", userAgent)
	}
	if (clone.Host == "" || strings.EqualFold(clone.Host, clone.URL.Host)) && clone.Header.Get("Authorization") == "" && clone.Header.Get("Proxy-Authorization") == "" && clone.Header.Get("Cookie") == "" {
		if address := nativeMirrorURL(settings.DownloadMirror, clone.URL.String()); address != clone.URL.String() {
			link, err := url.Parse(address)
			if err != nil {
				return nil, errors.New("下载镜像地址无效")
			}
			clone.URL = link
			clone.Host = ""
		}
	}
	if transport.base != nil {
		return transport.base.RoundTrip(clone)
	}
	transport.mu.Lock()
	key := settings.RequestProxyURL
	if settings.RequestDirect {
		key = "direct"
	}
	if transport.transport == nil || key != transport.proxyKey {
		if transport.transport != nil {
			transport.transport.CloseIdleConnections()
		}
		fresh := http.DefaultTransport.(*http.Transport).Clone()
		if settings.RequestDirect {
			fresh.Proxy = nil
		} else if settings.RequestProxyURL != "" {
			proxy, err := url.Parse(settings.RequestProxyURL)
			if err != nil {
				transport.mu.Unlock()
				return nil, errors.New("全局请求代理无效")
			}
			fresh.Proxy = http.ProxyURL(proxy)
		}
		transport.transport, transport.proxyKey = fresh, key
	}
	base := transport.transport
	transport.mu.Unlock()
	return base.RoundTrip(clone)
}

func (transport *nativeHTTPTransport) CloseIdleConnections() {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if transport.transport != nil {
		transport.transport.CloseIdleConnections()
	}
}

func nativeDownloadURL(source string) string {
	return nativeMirrorURL(currentNativeSettings().DownloadMirror, source)
}

func nativeMirrorURL(mirror, source string) string {
	if mirror == "" {
		return source
	}
	link, err := url.Parse(source)
	if err != nil || link.Scheme != "https" || link.User != nil || link.RawQuery != "" || link.Fragment != "" {
		return source
	}
	if strings.EqualFold(link.Host, "github.com") && strings.Contains(link.Path, "/releases/download/") || strings.EqualFold(link.Host, "raw.githubusercontent.com") {
		return mirror + source
	}
	return source
}

func nativeDataDirURL() (string, error) {
	dir, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	path := filepath.ToSlash(dir)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String(), nil
}
