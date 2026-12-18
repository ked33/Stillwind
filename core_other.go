//go:build !windows

package main

import (
	"context"
	"errors"
)

type coreProcess struct{}

func (*coreProcess) start(context.Context, string, bool, func(string)) (string, error) {
	return "", errors.New("Android VPN 服务尚未接入")
}

func (*coreProcess) stop() error { return nil }

func (*coreProcess) close() {}

func (*coreProcess) enableSystemProxy() error {
	return errors.New("Android 通过 VPN 接管设备流量")
}

func (*coreProcess) disableSystemProxy() error {
	return errors.New("Android 通过 VPN 接管设备流量")
}

func (*coreProcess) logSnapshot() string { return "" }

func (*coreProcess) clearLogs() {}

func (*coreProcess) validateProfile(context.Context, string) error {
	return errors.New("Android Mihomo 校验尚未接入")
}
