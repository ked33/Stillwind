package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type nativeValidationCheck struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	Detail       string `json:"detail,omitempty"`
	Milliseconds int64  `json:"milliseconds"`
}

type nativeValidationMemory struct {
	HeapAlloc  uint64 `json:"heapAlloc"`
	TotalAlloc uint64 `json:"totalAlloc"`
	Mallocs    uint64 `json:"mallocs"`
	Goroutines int    `json:"goroutines"`
}

type nativeValidationReport struct {
	Schema    int                     `json:"schema"`
	Version   string                  `json:"version"`
	Revision  string                  `json:"revision"`
	Platform  string                  `json:"platform"`
	Started   string                  `json:"started"`
	Completed string                  `json:"completed"`
	Passed    bool                    `json:"passed"`
	Checks    []nativeValidationCheck `json:"checks"`
	Before    nativeValidationMemory  `json:"before"`
	After     nativeValidationMemory  `json:"after"`
	Sandbox   string                  `json:"sandbox"`
}

func validationMemory() nativeValidationMemory {
	var state runtime.MemStats
	runtime.ReadMemStats(&state)
	return nativeValidationMemory{HeapAlloc: state.HeapAlloc, TotalAlloc: state.TotalAlloc, Mallocs: state.Mallocs, Goroutines: runtime.NumGoroutine()}
}

func (report *nativeValidationReport) check(ctx context.Context, name string, action func() error) {
	start := time.Now()
	err := ctx.Err()
	if err == nil {
		err = action()
	}
	item := nativeValidationCheck{Name: name, Status: "passed", Milliseconds: time.Since(start).Milliseconds()}
	if err != nil {
		item.Status = "failed"
		item.Detail = err.Error()
		report.Passed = false
	}
	report.Checks = append(report.Checks, item)
}

// Run only before the native UI/worker starts. An explicit --data-dir is required;
// every fixture is created in a fresh child directory, never in the user's store.
func runNativeValidation(ctx context.Context) (nativeValidationReport, error) {
	report := nativeValidationReport{Schema: 1, Version: appVersion, Revision: appRevision, Platform: runtime.GOOS + "/" + runtime.GOARCH, Started: time.Now().UTC().Format(time.RFC3339), Passed: true, Before: validationMemory()}
	configured := configuredDataDir.Load()
	if configured == nil || !filepath.IsAbs(*configured) {
		return report, errors.New("--validate 必须显式指定隔离 --data-dir")
	}
	if err := os.MkdirAll(*configured, 0700); err != nil {
		return report, err
	}
	sandbox, err := os.MkdirTemp(*configured, "validation-*")
	if err != nil {
		return report, err
	}
	report.Sandbox = sandbox
	configureDataDir(sandbox)
	defer configuredDataDir.Store(configured)
	previousCallbacks := currentPluginHostCallbacks()
	defer setPluginHostCallbacks(previousCallbacks)
	defer disposePluginRuntimes(context.Background())
	profilePath := filepath.Join(sandbox, "fixture.yaml")
	profile := []byte("mode: direct\nmixed-port: 0\nallow-lan: false\ntun: {enable: false}\ndns: {enable: false}\nrules: [MATCH,DIRECT]\ncustom-preserved: {label: '中文😀', values: [a,b]}\n")
	// YAML flow scalars containing commas need quotes to represent one rule.
	profile = []byte(strings.ReplaceAll(string(profile), "rules: [MATCH,DIRECT]", "rules: ['MATCH,DIRECT']"))
	report.check(ctx, "file-crud-and-source-preservation", func() error {
		if err := os.WriteFile(profilePath, profile, 0600); err != nil {
			return err
		}
		copyPath := filepath.Join(sandbox, "copy.yaml")
		if err := exportProfile(profilePath, copyPath); err != nil {
			return err
		}
		data, err := readProfileBytes(copyPath)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(profile, data) {
			return errors.New("导出改变源字节")
		}
		if err := os.Remove(copyPath); err != nil {
			return err
		}
		return nil
	})
	report.check(ctx, "yaml-semantic-roundtrip", func() error {
		var before, after map[string]any
		if err := yaml.Unmarshal(profile, &before); err != nil {
			return err
		}
		data, err := yaml.Marshal(before)
		if err != nil {
			return err
		}
		if err := yaml.Unmarshal(data, &after); err != nil {
			return err
		}
		if !reflect.DeepEqual(before, after) {
			return errors.New("YAML字段或顺序语义丢失")
		}
		return nil
	})
	report.check(ctx, "profile-library-crud", func() error {
		library := profileLibrary{Profiles: []savedProfile{{Name: "fixture", Path: profilePath}}}
		if err := library.save(); err != nil {
			return err
		}
		if err := library.duplicateCurrent("copy"); err != nil {
			return err
		}
		if err := library.moveCurrent(-1); err != nil {
			return err
		}
		if err := library.renameCurrent("renamed"); err != nil {
			return err
		}
		if err := library.forgetCurrent(); err != nil {
			return err
		}
		if err := library.save(); err != nil {
			return err
		}
		read, err := readLibrary()
		if err != nil {
			return err
		}
		if len(read.Profiles) != 1 || read.current() != profilePath {
			return errors.New("配置CRUD结果不一致")
		}
		return nil
	})
	report.check(ctx, "plugin-module-file-and-native-form-contract", func() error {
		var interacted bool
		setPluginHostCallbacks(pluginHostCallbacks{Interact: func(_ context.Context, request pluginUIRequest) (any, error) {
			if request.Kind != "form" || request.Title != "validation" {
				return nil, errors.New("原生表单桥接参数丢失")
			}
			interacted = true
			return map[string]any{"answer": "中文😀"}, nil
		}})
		if err := os.WriteFile(filepath.Join(sandbox, "helper.js"), []byte("export const format = value => 'module:' + value;"), 0600); err != nil {
			return err
		}
		code := `import {format} from './helper.js'; export const onRun = async () => { await Plugins.WriteFile('validation-crud.txt','original'); const old=await Plugins.ReadFile('validation-crud.txt'); const form=await Plugins.ShowNativeUI({title:'validation',fields:[{key:'answer',type:'text'}]}); await Plugins.RemoveFile('validation-crud.txt'); return format(old+':'+form.answer); };`
		file := filepath.Join(sandbox, "validation-plugin.js")
		if err := os.WriteFile(file, []byte(code), 0600); err != nil {
			return err
		}
		store, err := openPluginLibrary()
		if err != nil {
			return err
		}
		if err := store.install(ctx, file, "validation"); err != nil {
			return err
		}
		result, err := store.run(ctx, "1")
		if err != nil {
			return err
		}
		if !interacted || !strings.Contains(result, "module:original:中文😀") {
			return errors.New("模块或原生表单合同未满足")
		}
		return store.changeContext(ctx, "1", true)
	})
	report.check(ctx, "legacy-migration-and-backup-roundtrip", func() error {
		plan, err := previewLegacyMigration(profilePath)
		if err != nil {
			return err
		}
		library, err := readLibrary()
		if err != nil {
			return err
		}
		if _, err := plan.importInto(&library); err != nil {
			return err
		}
		archive := filepath.Join(*configured, "validation-"+filepath.Base(sandbox)+".zip")
		if _, err := createDataBackup(archive); err != nil {
			return err
		}
		restored, err := restoreDataBackup(archive)
		if err != nil {
			return err
		}
		if _, err := applyRestoredDataBackup(restored); err != nil {
			return err
		}
		source, err := readProfileBytes(profilePath)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(source, profile) {
			return errors.New("迁移/恢复修改了源文件")
		}
		return nil
	})
	report.check(ctx, "android-tun-conversion-contract", func() error {
		doc, err := parseProfileYAML([]byte("ipv6: true\ntun: {mtu: 1500, enable: true, include-package: [com.android.settings]}\ncustom-preserved: true\n"))
		if err != nil {
			return err
		}
		options, err := readAndroidTUNOptions(doc)
		if err != nil {
			return err
		}
		data, err := androidVPNProfile(doc, 99, options)
		if err != nil {
			return err
		}
		var value map[string]any
		if err := yaml.Unmarshal(data, &value); err != nil {
			return err
		}
		tun, _ := value["tun"].(map[string]any)
		if tun["file-descriptor"] != 99 || tun["auto-route"] != false || value["custom-preserved"] != true {
			return errors.New("Android转换字段错误")
		}
		return nil
	})
	if runtime.GOOS == "windows" {
		report.check(ctx, "actual-core-controller-start-stop", func() error { return validateIsolatedWindowsCore(ctx, sandbox) })
	} else {
		report.Checks = append(report.Checks, nativeValidationCheck{Name: "actual-core-controller-start-stop", Status: "skipped", Detail: "Android实际VPN由.smoke仪器测试验证，不以配置转换代替"})
	}
	report.Checks = append(report.Checks, nativeValidationCheck{Name: "native-menu-and-visible-ui", Status: "skipped", Detail: "由Windows UI Automation及Android UiAutomator验证"})
	if err := disposePluginRuntimes(ctx); err != nil {
		report.Checks = append(report.Checks, nativeValidationCheck{Name: "plugin-runtime-cleanup", Status: "failed", Detail: err.Error()})
		report.Passed = false
	}
	runtime.GC()
	report.After = validationMemory()
	report.Completed = time.Now().UTC().Format(time.RFC3339)
	if !report.Passed {
		return report, errors.New("隔离验收存在失败项，详见JSON报告")
	}
	return report, nil
}

func validateIsolatedWindowsCore(ctx context.Context, sandbox string) error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	address := listener.Addr().String()
	listener.Close()
	file := filepath.Join(sandbox, "core-validation.yaml")
	data := []byte("mode: direct\nmixed-port: 0\nallow-lan: false\ntun: {enable: false}\ndns: {enable: false}\nexternal-controller: '" + address + "'\nsecret: validation-local-only\nrules: ['MATCH,DIRECT']\n")
	if err := os.WriteFile(file, data, 0600); err != nil {
		return err
	}
	var kernel coreProcess
	defer kernel.stop()
	if _, err := kernel.start(ctx, file, false, func(string) {}); err != nil {
		return err
	}
	api, err := loadController(file)
	if err != nil {
		return err
	}
	readyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		if _, err = api.version(readyCtx); err == nil {
			break
		}
		select {
		case <-readyCtx.Done():
			return errors.New("核心控制器未就绪")
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := api.setMode(ctx, "direct"); err != nil {
		return err
	}
	if _, err := api.connections(ctx); err != nil {
		return err
	}
	if err := kernel.stop(); err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/version", nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: nil}}
	if response, err := client.Do(request); err == nil {
		response.Body.Close()
		return errors.New("停止后控制器仍监听")
	}
	return nil
}

func writeNativeValidationReport(path string, report nativeValidationReport) error {
	if !filepath.IsAbs(path) {
		return errors.New("验收报告必须使用绝对路径")
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	return writePluginFile(path, append(data, '\n'))
}

func (report nativeValidationReport) summary() string {
	passed, failed, skipped := 0, 0, 0
	for _, check := range report.Checks {
		switch check.Status {
		case "passed":
			passed++
		case "failed":
			failed++
		case "skipped":
			skipped++
		}
	}
	return fmt.Sprintf("隔离验收通过%d、失败%d、未执行%d；Go堆%d字节、goroutines %d", passed, failed, skipped, report.After.HeapAlloc, report.After.Goroutines)
}
