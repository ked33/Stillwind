//go:build !windows

package main

import (
	"context"
	"errors"
)

type coreProcess struct{}

func (*coreProcess) start(context.Context, string, func(string)) (string, error) {
	return "", errors.New("Android VPN 服务尚未接入")
}

func (*coreProcess) stop() error { return nil }

func (*coreProcess) close() {}
