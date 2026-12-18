//go:build !windows

package main

import (
	"encoding/json"
	"errors"
)

func decodeStagedUpdate(data []byte, stage *stagedAppUpdate) error {
	return json.Unmarshal(data, stage)
}
func scheduleAppInstall() error {
	return errors.New("Android 请使用系统安装器安装已下载的 APK")
}
