package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"gopkg.in/yaml.v3"
)

const internetSettings = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

var internetSetOption = windows.NewLazySystemDLL("wininet.dll").NewProc("InternetSetOptionW")

type proxyRegistry struct {
	enabled    uint64
	server     string
	hasEnabled bool
	hasServer  bool
	override string
	hasOverride bool
}

type proxyLease struct {
	previous proxyRegistry
	applied proxyRegistry
	kind string
	bypass string
}

func proxySnapshot(key registry.Key) (proxyRegistry, error) {
	value, _, enableErr := key.GetIntegerValue("ProxyEnable")
	server, _, serverErr := key.GetStringValue("ProxyServer")
	if enableErr != nil && !errors.Is(enableErr, registry.ErrNotExist) {
		return proxyRegistry{}, enableErr
	}
	if serverErr != nil && !errors.Is(serverErr, registry.ErrNotExist) {
		return proxyRegistry{}, serverErr
	}
	override, _, overrideErr := key.GetStringValue("ProxyOverride")
	if overrideErr != nil && !errors.Is(overrideErr, registry.ErrNotExist) {
		return proxyRegistry{}, overrideErr
	}
	return proxyRegistry{value, server, enableErr == nil, serverErr == nil, override, overrideErr == nil}, nil
}

func restoreProxy(key registry.Key, snapshot proxyRegistry) error {
	write := func(name string, exists bool, set func() error) error {
		if exists {
			return set()
		}
		err := key.DeleteValue(name)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	return errors.Join(
		write("ProxyEnable", snapshot.hasEnabled, func() error {
			return key.SetDWordValue("ProxyEnable", uint32(snapshot.enabled))
		}),
		write("ProxyOverride", snapshot.hasOverride, func() error {
			return key.SetStringValue("ProxyOverride", snapshot.override)
		}),
		write("ProxyServer", snapshot.hasServer, func() error {
			return key.SetStringValue("ProxyServer", snapshot.server)
		}),
	)
}

func notifyProxyChange() {
	internetSetOption.Call(0, 39, 0, 0)
	internetSetOption.Call(0, 37, 0, 0)
}

func proxyEndpoint(path, kind string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxProfileBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxProfileBytes {
		return "", errors.New("配置超过 8 MiB")
	}
	var ports struct {
		Mixed int `yaml:"mixed-port"`
		HTTP  int `yaml:"port"`
		SOCKS int `yaml:"socks-port"`
		Bind  string `yaml:"bind-address"`
	}
	if err := yaml.Unmarshal(data, &ports); err != nil {
		return "", errors.New("无法读取代理端口")
	}
	port := ports.Mixed
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "":
		if port == 0 {
			port = ports.HTTP
		}
	case "mixed":
	case "http":
		port = ports.HTTP
	case "socks":
		port = ports.SOCKS
	default:
		return "", errors.New("请选择 http、socks 或 mixed")
	}
	if port < 1 || port > 65535 {
		return "", errors.New("所选代理端口未启用")
	}
	host := "127.0.0.1"
	switch strings.TrimSpace(ports.Bind) {
	case "::", "::1":
		host = "::1"
	case "", "*", "0.0.0.0", "127.0.0.1":
	default:
		return "", errors.New("系统代理仅接入本机回环监听")
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func (p *coreProcess) enableSystemProxy(ctx context.Context, kind, bypass string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cmd == nil {
		return errors.New("请先启动 Mihomo")
	}
	if p.proxy != nil {
		return nil
	}
	server, err := proxyEndpoint(p.profile, kind)
	if err != nil {
		return err
	}
	readyCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	dialer := net.Dialer{Timeout: 500 * time.Millisecond}
	retry := time.NewTicker(100 * time.Millisecond)
	defer retry.Stop()
	for {
		conn, err := dialer.DialContext(readyCtx, "tcp", server)
		if err == nil {
			conn.Close()
			break
		}
		select {
		case <-p.done:
			return errors.New("Mihomo 已退出")
		case <-readyCtx.Done():
			return errors.New("Mihomo 代理端口尚未就绪")
		case <-retry.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-p.done:
		return errors.New("Mihomo 已退出")
	default:
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, internetSettings, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	old, err := proxySnapshot(key)
	if err != nil {
		return err
	}
	if strings.EqualFold(strings.TrimSpace(kind), "socks") {
		server = "socks=" + server
	}
	applied := old
	applied.enabled, applied.hasEnabled = 1, true
	applied.server, applied.hasServer = server, true
	if bypass = strings.TrimSpace(bypass); bypass != "" {
		applied.override, applied.hasOverride = bypass, true
	}
	if err := restoreProxy(key, applied); err != nil {
		restoreErr := restoreProxy(key, old)
		notifyProxyChange()
		return errors.Join(err, restoreErr)
	}
	p.proxy = &proxyLease{previous: old, applied: applied, kind: kind, bypass: bypass}
	notifyProxyChange()
	return nil
}

func (p *coreProcess) systemProxySettings() (enabled bool, kind, bypass string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.proxy == nil {
		return false, "", ""
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, internetSettings, registry.QUERY_VALUE)
	if err != nil {
		return false, "", ""
	}
	defer key.Close()
	current, err := proxySnapshot(key)
	if err != nil || current != p.proxy.applied {
		return false, "", ""
	}
	return true, p.proxy.kind, p.proxy.bypass
}

func (p *coreProcess) disableSystemProxy() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.releaseProxyLocked()
}

func (p *coreProcess) releaseProxyLocked() error {
	if p.proxy == nil {
		return nil
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, internetSettings, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	current, err := proxySnapshot(key)
	if err != nil {
		return err
	}
	if current == p.proxy.applied {
		if err := restoreProxy(key, p.proxy.previous); err != nil {
			return err
		}
		notifyProxyChange()
	}
	p.proxy = nil
	return nil
}
