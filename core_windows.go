package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
)

type coreProcess struct {
	mu sync.Mutex
	cmd *exec.Cmd
	done chan struct{}
	closed bool
	profile string
	proxy *proxyLease
	logs coreLog
}

func (p *coreProcess) start(ctx context.Context, profile string, exited func(string)) (string, error) {
	if profile == "" {
		return "", errors.New("请先导入配置")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", errors.New("应用正在退出")
	}
	if p.cmd != nil {
		return "", errors.New("核心已启动，请先停止")
	}
	binary, err := mihomoBinary()
	if err != nil {
		return "", err
	}
	p.logs.clear()
	if err := p.checkProfile(ctx, binary, profile); err != nil {
		return "", err
	}
	dir := filepath.Dir(profile)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	cmd := exec.Command(binary, "-d", dir, "-f", profile)
	cmd.Stdout, cmd.Stderr = &p.logs, &p.logs
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan struct{})
	p.cmd, p.done, p.profile = cmd, done, profile
	go func() {
		err := cmd.Wait()
		close(done)
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.cmd != cmd {
			return
		}
		p.cmd, p.done, p.profile = nil, nil, ""
		if err = errors.Join(err, p.releaseProxyLocked()); err != nil {
			exited("Mihomo 异常退出：" + err.Error())
		} else {
			exited("Mihomo 已退出")
		}
	}()
	return "Mihomo 进程已启动", nil
}

func (p *coreProcess) stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopLocked()
}

func (p *coreProcess) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	_ = p.stopLocked()
}

func (p *coreProcess) stopLocked() error {
	proxyErr := p.releaseProxyLocked()
	if p.cmd == nil {
		return proxyErr
	}
	if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	<-p.done
	p.cmd, p.done, p.profile = nil, nil, ""
	return proxyErr
}

func (p *coreProcess) logSnapshot() string { return p.logs.snapshot() }

func (p *coreProcess) clearLogs() { p.logs.clear() }

func mihomoBinary() (string, error) {
	app, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(app), "mihomo.exe"), nil
}

func (p *coreProcess) checkProfile(ctx context.Context, binary, profile string) error {
	check := exec.CommandContext(ctx, binary, "-d", filepath.Dir(profile), "-f", profile, "-t")
	check.Stdout, check.Stderr = &p.logs, &p.logs
	check.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := check.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Mihomo 配置校验失败，请查看核心日志，并检查核心文件及相对路径引用")
	}
	return nil
}

func (p *coreProcess) validateProfile(ctx context.Context, profile string) error {
	if profile == "" {
		return errors.New("请先选中配置")
	}
	binary, err := mihomoBinary()
	if err != nil {
		return err
	}
	return p.checkProfile(ctx, binary, profile)
}
