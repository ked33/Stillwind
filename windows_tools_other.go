//go:build !windows

package main

import (
	"context"
	"errors"
)

func listUWPLoopback(context.Context) (string, error) {
	return "", errors.New("UWP Loopback 仅适用于 Windows")
}
func changeUWPLoopback(context.Context, string, bool) error {
	return errors.New("UWP Loopback 仅适用于 Windows")
}
func (*systemDNSLease) apply(context.Context, int, string) error {
	return errors.New("Windows 系统 DNS 仅适用于 Windows")
}
func (*systemDNSLease) restore(context.Context) error { return nil }
func (*systemDNSLease) restoreOnExit() error          { return nil }
