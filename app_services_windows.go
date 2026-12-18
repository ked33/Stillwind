package main

import (
	"context"
	"errors"
	"golang.org/x/sys/windows/registry"
	"net"
	"strconv"
	"strings"
)

func currentSystemProxy(ctx context.Context) (string, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, internetSettings, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer key.Close()
	snapshot, err := proxySnapshot(key)
	if err != nil {
		return "", err
	}
	if snapshot.enabled == 0 {
		return "", nil
	}
	return snapshot.server, nil
}
func currentSystemProxyBypass(ctx context.Context) (string, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, internetSettings, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer key.Close()
	snapshot, err := proxySnapshot(key)
	return snapshot.override, err
}
func applyApplicationSystemProxy(ctx context.Context, kernel *coreProcess, enabled bool, server, kind, bypass string, services []string) error {
	if !enabled {
		return kernel.disableSystemProxy()
	}
	if server != "" {
		kernel.mu.Lock()
		path := kernel.profile
		kernel.mu.Unlock()
		endpoint, err := proxyEndpoint(path, kind)
		if err != nil {
			return err
		}
		normalized := strings.TrimPrefix(strings.TrimPrefix(server, "http://"), "socks=")
		if normalized != endpoint {
			return errors.New("系统代理地址必须匹配运行中核心的本机监听端口")
		}
	}
	return kernel.enableSystemProxy(ctx, kind, bypass)
}
func applyApplicationDNS(ctx context.Context, lease *systemDNSLease, servers string, services []string) error {
	if strings.TrimSpace(servers) == "" {
		return lease.restore(ctx)
	}
	if len(services) != 1 {
		return errors.New("请指定一个网卡名称或 InterfaceIndex，避免修改未知网卡")
	}
	index, err := strconv.Atoi(services[0])
	if err != nil {
		interfaces, listErr := net.Interfaces()
		if listErr != nil {
			return listErr
		}
		for _, item := range interfaces {
			if item.Name == services[0] {
				index = item.Index
				err = nil
				break
			}
		}
	}
	if err != nil || index < 1 {
		return errors.New("找不到所选网卡")
	}
	return lease.apply(ctx, index, servers)
}
func (kernel *coreProcess) controllerProfile() string {
	kernel.mu.Lock()
	defer kernel.mu.Unlock()
	return kernel.profile
}
