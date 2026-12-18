package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func localCoreVersion(ctx context.Context, binary string) (string, error) {
	cmd := exec.CommandContext(ctx, binary, "-v")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	output, err := cmd.Output()
	if err != nil {
		return "", errors.New("无法读取本地 Mihomo 版本")
	}
	return string(output), nil
}

func (p *coreProcess) updateCore(ctx context.Context, channel, cpu string) (string, error) {
	release, err := getRelease(ctx, coreRepository, channel)
	if err != nil {
		return "", err
	}
	asset, err := selectCoreAsset(release, cpu)
	if err != nil {
		return "", err
	}
	archive, err := downloadReleaseAsset(ctx, asset)
	if err != nil {
		return "", err
	}
	defer os.Remove(archive)
	binary, err := mihomoBinary()
	if err != nil {
		return "", err
	}
	temporary, err := os.CreateTemp(filepath.Dir(binary), ".mihomo-update-*.exe")
	if err != nil {
		return "", err
	}
	staged := temporary.Name()
	temporary.Close()
	os.Remove(staged)
	defer os.Remove(staged)
	if err := extractUpdateFile(archive, "mihomo.exe", staged, true); err != nil {
		return "", err
	}
	version, err := localCoreVersion(ctx, staged)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.cmd != nil {
		return "", errors.New("请停止核心后再安装更新")
	}
	backup := binary + ".previous"
	if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	hadPrevious := false
	if err := os.Rename(binary, backup); err == nil {
		hadPrevious = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.Rename(staged, binary); err != nil {
		if hadPrevious {
			return "", errors.Join(err, os.Rename(backup, binary))
		}
		return "", err
	}
	return "核心已更新：" + version, nil
}

func (p *coreProcess) rollbackCore() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.cmd != nil {
		return errors.New("请停止核心后再回滚")
	}
	binary, err := mihomoBinary()
	if err != nil {
		return err
	}
	backup := binary + ".previous"
	if _, err := os.Stat(backup); err != nil {
		return errors.New("没有可回滚的核心版本")
	}
	swap := binary + ".swap"
	if _, err := os.Stat(swap); err == nil {
		return errors.New("检测到未完成的回滚，请先处理 .swap 核心文件")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(binary, swap); err != nil {
		return err
	}
	if err := os.Rename(backup, binary); err != nil {
		return errors.Join(err, os.Rename(swap, binary))
	}
	return os.Rename(swap, backup)
}

func (settings coreLaunchSettings) summary() string {
	return fmt.Sprintf("%s · %s", settings.Channel, settings.CPU)
}
