//go:build !windows && !android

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

func (*coreProcess) runningController() (controller, error) {
	return controller{}, errors.New("此平台没有运行中的核心")
}

func (*coreProcess) enableSystemProxy(context.Context, string, string) error {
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

func (*coreProcess) startAndroid(context.Context, string, string, func(string)) (string, error) {
	return "", errors.New("此平台不使用 Android VPN")
}

func (*coreProcess) systemProxySettings() (bool, string, string) {
	return false, "", ""
}
