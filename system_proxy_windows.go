package main

import (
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
}

type proxyLease struct {
	previous proxyRegistry
	server   string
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
	return proxyRegistry{value, server, enableErr == nil, serverErr == nil}, nil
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
		write("ProxyServer", snapshot.hasServer, func() error {
			return key.SetStringValue("ProxyServer", snapshot.server)
		}),
	)
}

func notifyProxyChange() {
	internetSetOption.Call(0, 39, 0, 0)
	internetSetOption.Call(0, 37, 0, 0)
}

func proxyEndpoint(path string) (string, error) {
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
		Bind  string `yaml:"bind-address"`
	}
	if err := yaml.Unmarshal(data, &ports); err != nil {
		return "", errors.New("无法读取代理端口")
	}
	port := ports.Mixed
	if port == 0 {
		port = ports.HTTP
	}
	if port < 1 || port > 65535 {
		return "", errors.New("请配置有效的 mixed-port 或 port")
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

func (p *coreProcess) enableSystemProxy() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cmd == nil {
		return errors.New("请先启动 Mihomo")
	}
	if p.proxy != nil {
		return nil
	}
	server, err := proxyEndpoint(p.profile)
	if err != nil {
		return err
	}
	conn, err := net.DialTimeout("tcp", server, time.Second)
	if err != nil {
		return errors.New("Mihomo 代理端口尚未就绪")
	}
	conn.Close()
	key, err := registry.OpenKey(registry.CURRENT_USER, internetSettings, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	old, err := proxySnapshot(key)
	if err != nil {
		return err
	}
	if err := key.SetStringValue("ProxyServer", server); err != nil {
		return err
	}
	if err := key.SetDWordValue("ProxyEnable", 1); err != nil {
		restoreErr := restoreProxy(key, old)
		notifyProxyChange()
		return errors.Join(err, restoreErr)
	}
	p.proxy = &proxyLease{previous: old, server: server}
	notifyProxyChange()
	return nil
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
	if current.hasEnabled && current.enabled == 1 && current.hasServer && current.server == p.proxy.server {
		if err := restoreProxy(key, p.proxy.previous); err != nil {
			return err
		}
		notifyProxyChange()
	}
	p.proxy = nil
	return nil
}
