package main

import (
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
)

var nativeDataDir atomic.Pointer[string]
var configuredDataDir atomic.Pointer[string]

func configureDataDir(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	path = filepath.Clean(path)
	configuredDataDir.Store(&path)
	return true
}

func setNativeDataDir(path string) {
	if runtime.GOOS == "android" && filepath.IsAbs(path) {
		nativeDataDir.CompareAndSwap(nil, &path)
	}
}

func stillwindDataDir() (string, error) {
	if path := configuredDataDir.Load(); path != nil {
		return *path, nil
	}
	if path := nativeDataDir.Load(); path != nil {
		return filepath.Join(*path, "Stillwind"), nil
	}
	if runtime.GOOS == "windows" {
		if app, err := os.Executable(); err == nil {
			if marker, err := os.Stat(filepath.Join(filepath.Dir(app), ".portable")); err == nil && marker.Mode().IsRegular() {
				return filepath.Join(filepath.Dir(app), "data"), nil
			}
		}
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "Stillwind"), nil
}
