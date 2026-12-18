//go:build !windows

package main

import "errors"

func prepareDesktopElevation() error { return errors.New("此平台不使用 Windows 管理员权限") }
func desktopAfterRun() error         { return nil }
