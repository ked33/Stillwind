//go:build !windows

package main

import (
	"context"
	"errors"
)

func currentSystemProxy(context.Context) (string, error)       { return "", nil }
func currentSystemProxyBypass(context.Context) (string, error) { return "", nil }
func applyApplicationSystemProxy(context.Context, *coreProcess, bool, string, string, string, []string) error {
	return errors.New("Android 通过 VPN 接管流量，请使用 Android VPN 系统代理选项")
}
func applyApplicationDNS(context.Context, *systemDNSLease, string, []string) error {
	return errors.New("Android DNS 通过 VPN 配置和底层网络管理")
}
func (kernel *coreProcess) controllerProfile() string { return "" }
