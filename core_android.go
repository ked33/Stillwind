package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/metacubex/mihomo/component/dialer"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/hub"
	"github.com/metacubex/mihomo/hub/executor"
	"github.com/metacubex/mihomo/listener"
	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"
)

var androidVPNLink atomic.Pointer[vpnTransport]

func init() {
	runVPNWorker = func() bool {
		socket := os.Getenv("STILLWIND_VPN_SOCKET")
		if socket == "" {
			return false
		}
		setNativeDataDir(os.Getenv("NSGO_DATA_DIR"))
		library, err := readLibrary()
		if err != nil || library.current() == "" {
			return true
		}
		var kernel coreProcess
		defer kernel.close()
		done := make(chan struct{})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		path := library.current()
		if _, err := kernel.startAndroid(ctx, path, socket, func(string) { close(done) }); err != nil {
			return true
		}
		kernel.mu.Lock()
		controllerData := append([]byte(nil), kernel.controllerData...)
		kernel.mu.Unlock()
		preparedPath, err := writeProfile(filepath.Dir(path), controllerData)
		if err != nil {
			return true
		}
		defer os.Remove(preparedPath)
		if control, err := loadControllerBytes(controllerData); err == nil {
			var fields struct {
				DNS struct {
					Nameservers []string `yaml:"nameserver"`
				} `yaml:"dns"`
			}
			_ = yaml.Unmarshal(controllerData, &fields)
			follows := false
			for _, server := range fields.DNS.Nameservers {
				if server == "system" {
					follows = true
				}
			}
			data, _ := json.Marshal(map[string]any{"address": control.address, "secret": control.secret, "followSystemDNS": follows})
			if err := os.WriteFile(preparedPath+".controller.json", data, 0600); err != nil {
				return true
			}
			defer os.Remove(preparedPath + ".controller.json")
		}
		ready := filepath.Join(os.Getenv("NSGO_CACHE_DIR"), socket)
		defer os.Remove(ready + ".tmp")
		if os.WriteFile(ready+".tmp", []byte(preparedPath), 0600) != nil || os.Rename(ready+".tmp", ready) != nil {
			return true
		}
		defer os.Remove(ready)
		<-done
		return true
	}

	dialer.DefaultSocketHook = func(network, address string, conn syscall.RawConn) error {
		if link := androidVPNLink.Load(); link != nil {
			return link.protect(network, address, conn)
		}
		return nil
	}
}

type coreProcess struct {
	mu             sync.Mutex
	link           *vpnTransport
	closed         bool
	controllerData []byte
}

func (p *coreProcess) start(context.Context, string, bool, func(string)) (string, error) {
	return "", errors.New("请通过 Android VPN 服务启动核心")
}

func (p *coreProcess) startAndroid(ctx context.Context, profile, socket string, exited func(string)) (string, error) {
	if profile == "" {
		return "", errors.New("请先选中配置")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.link != nil {
		return "", errors.New("VPN 已连接或应用正在退出")
	}
	document, err := openProfileDocument(profile)
	if err != nil {
		return "", err
	}
	if err := prepareCoreDocument(ctx, profile, document); err != nil {
		return "", err
	}
	if err := applyAndroidRuntimePolicy(document); err != nil {
		return "", err
	}
	options, err := readAndroidTUNOptions(document)
	if err != nil {
		return "", err
	}
	if dir, err := stillwindDataDir(); err == nil {
		if data, err := os.ReadFile(filepath.Join(dir, "android-vpn-settings.json")); err == nil && len(data) <= 65536 {
			var policy androidRuntimePolicy
			if json.Unmarshal(data, &policy) == nil && policy.SystemProxy {
				var ports struct {
					HTTP  int    `yaml:"port"`
					Mixed int    `yaml:"mixed-port"`
					Bind  string `yaml:"bind-address"`
				}
				if document.Decode(&ports) == nil {
					options.ProxyPort = ports.Mixed
					if options.ProxyPort == 0 {
						options.ProxyPort = ports.HTTP
					}
					if ports.Bind != "" && ports.Bind != "*" && ports.Bind != "0.0.0.0" && ports.Bind != "127.0.0.1" && ports.Bind != "::" && ports.Bind != "::1" {
						return "", errors.New("Android 系统 HTTP 代理需要本机回环监听")
					}
					options.ProxyHost = "127.0.0.1"
					if ports.Bind == "::" || ports.Bind == "::1" {
						options.ProxyHost = "::1"
					}
				}
			}
		}
	}
	link, err := waitForVPNService(ctx, socket)
	if err != nil {
		return "", err
	}
	transferred := false
	defer func() {
		if !transferred {
			link.close()
		}
	}()
	fd, err := link.receiveTUN(options)
	if err != nil {
		return "", err
	}
	data, err := androidVPNProfile(document, fd, options)
	if err != nil {
		unix.Close(fd)
		return "", err
	}
	C.SetHomeDir(filepath.Dir(profile))
	C.SetConfig(profile)
	androidVPNLink.Store(link)
	config, err := executor.ParseWithBytes(data)
	if err != nil {
		androidVPNLink.Store(nil)
		unix.Close(fd)
		return "", errors.New("Mihomo 无法解析 Android VPN 配置")
	}
	hub.ApplyConfig(config)
	if active := listener.GetTunConf(); !active.Enable || active.FileDescriptor != fd {
		executor.Shutdown()
		androidVPNLink.Store(nil)
		return "", errors.New("Mihomo 未成功接入 TUN")
	}
	p.link = link
	p.controllerData = append([]byte(nil), data...)
	transferred = true
	go func() {
		link.waitForDisconnect()
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.link == link {
			p.stopLocked()
			exited("Android VPN 已断开")
		}
	}()
	return "Android VPN 已连接", nil
}

func waitForVPNService(ctx context.Context, socket string) (*vpnTransport, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		link, err := dialVPNTransport(ctx, socket)
		if err == nil {
			return link, nil
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, errors.New("Android VPN 服务未就绪")
		case <-timer.C:
		}
	}
}

func (p *coreProcess) stopLocked() {
	if p.link == nil {
		return
	}
	link := p.link
	p.link = nil
	p.controllerData = nil
	link.close()
	executor.Shutdown()
	androidVPNLink.Store(nil)
}

func (p *coreProcess) stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopLocked()
	return nil
}

func (p *coreProcess) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.stopLocked()
}

func (p *coreProcess) runningController() (controller, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return loadControllerBytes(p.controllerData)
}

func (*coreProcess) enableSystemProxy(context.Context, string, string) error {
	return errors.New("Android 通过 VPN 接管设备流量")
}

func (*coreProcess) disableSystemProxy() error {
	return errors.New("Android 通过 VPN 接管设备流量")
}

func (*coreProcess) logSnapshot() string { return "" }
func (*coreProcess) clearLogs()          {}

func (*coreProcess) validateProfile(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if path == "" {
		return errors.New("请先选中配置")
	}
	document, err := openProfileDocument(path)
	if err != nil {
		return err
	}
	_, err = readAndroidTUNOptions(document)
	return err
}

func (*coreProcess) systemProxySettings() (bool, string, string) {
	return false, "", ""
}
