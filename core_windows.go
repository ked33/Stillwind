package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"

	"golang.org/x/sys/windows"
	"gopkg.in/yaml.v3"
)

type coreProcess struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	done    chan struct{}
	closed  bool
	profile string
	proxy   *proxyLease
	logs    coreLog
}

func (p *coreProcess) start(ctx context.Context, profile string, forceTUN bool, exited func(string)) (string, error) {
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
	document, err := openProfileDocument(profile)
	if err != nil {
		return "", err
	}
	before, err := yaml.Marshal(document)
	if err != nil {
		return "", err
	}
	if err := prepareCoreDocument(ctx, profile, document); err != nil {
		return "", err
	}
	after, err := yaml.Marshal(document)
	if err != nil {
		return "", err
	}
	enabled, err := tunEnabled(document)
	if err != nil {
		return "", err
	}
	if (enabled || forceTUN) && !windows.GetCurrentProcessToken().IsElevated() {
		return "", errors.New("Windows TUN 需要以管理员身份运行 Stillwind")
	}
	config := profile
	var temporary string
	if forceTUN || !bytes.Equal(before, after) {
		data := after
		var err error
		if forceTUN {
			data, err = withWindowsTUN(document)
		}
		if err != nil {
			return "", err
		}
		temporary, err = writeProfile(filepath.Dir(profile), data)
		if err != nil {
			return "", err
		}
		config = temporary
	}
	started := false
	defer func() {
		if !started && temporary != "" {
			_ = os.Remove(temporary)
		}
	}()
	if err := seedRuleProviderCaches(profile, document); err != nil {
		return "", err
	}
	p.logs.clear()
	if err := p.checkProfile(ctx, binary, config); err != nil {
		return "", err
	}
	settings, err := readCoreLaunchSettings()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(profile)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	cmd := exec.Command(binary, "-d", dir, "-f", config)
	applyCoreLaunchSettings(cmd, settings)
	cmd.Stdout, cmd.Stderr = &p.logs, &p.logs
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	started = true
	done := make(chan struct{})
	p.cmd, p.done, p.profile = cmd, done, config
	go func() {
		err := cmd.Wait()
		if temporary != "" {
			_ = os.Remove(temporary)
		}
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
	settings, err := readConnectionSettings()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	if err == nil && settings.KeepCore && p.cmd != nil {
		_ = p.releaseProxyLocked()
		return
	}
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

func (p *coreProcess) runningController() (controller, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return loadController(p.profile)
}

func mihomoBinary() (string, error) {
	app, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(app), "mihomo.exe"), nil
}

func (p *coreProcess) checkProfile(ctx context.Context, binary, profile string) error {
	check := exec.CommandContext(ctx, binary, "-d", filepath.Dir(profile), "-f", profile, "-t")
	settings, err := readCoreLaunchSettings()
	if err != nil {
		return err
	}
	applyCoreLaunchSettings(check, settings)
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

func (*coreProcess) startAndroid(context.Context, string, string, func(string)) (string, error) {
	return "", errors.New("此平台不使用 Android VPN")
}
