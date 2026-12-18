package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func coreStatus() string {
	app, err := os.Executable()
	if err != nil {
		return "Could not locate the application directory."
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, filepath.Join(filepath.Dir(app), "mihomo.exe"), "-v")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	output, err := cmd.Output()
	if err != nil {
		return "Mihomo unavailable. Place mihomo.exe beside Stillwind."
	}
	return strings.TrimSpace(strings.SplitN(string(output), "\n", 2)[0])
}
