//go:build !windows

package main

import (
	"context"
	"errors"
)

func (p *coreProcess) updateCore(context.Context, string, string) (string, error) {
	return "", errors.New("Android Mihomo 随 APK 更新")
}
func (p *coreProcess) rollbackCore() error { return errors.New("Android Mihomo 随 APK 更新") }
func mihomoBinary() (string, error)        { return "", errors.New("Android Mihomo 已内嵌") }
func localCoreVersion(context.Context, string) (string, error) {
	return "", errors.New("请从运行中的 Mihomo 查询版本")
}
