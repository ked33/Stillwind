package main

import (
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
)

var nativeDataDir atomic.Pointer[string]

func setNativeDataDir(path string) {
	if runtime.GOOS == "android" && filepath.IsAbs(path) {
		nativeDataDir.CompareAndSwap(nil, &path)
	}
}

func stillwindDataDir() (string, error) {
	if path := nativeDataDir.Load(); path != nil {
		return filepath.Join(*path, "Stillwind"), nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "Stillwind"), nil
}
