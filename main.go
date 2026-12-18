package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"gopkg.in/yaml.v3"
)

var runVPNWorker func() bool

func main() {
	dataDirectorySet := false
	for index, arg := range os.Args[1:] {
		if arg == "--data-dir" && index+2 < len(os.Args) {
			dataDirectorySet = configureDataDir(os.Args[index+2])
		}
	}
	for _, arg := range os.Args[1:] {
		if arg == "--validate" {
			if !dataDirectorySet {
				fmt.Fprintln(os.Stderr, "--validate 需要显式 --data-dir 绝对路径")
				os.Exit(2)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			report, err := runNativeValidation(ctx)
			output := ""
			for index, value := range os.Args[1:] {
				if value == "--validation-output" && index+2 < len(os.Args) {
					output = os.Args[index+2]
				}
			}
			if output != "" {
				if writeErr := writeNativeValidationReport(output, report); writeErr != nil {
					fmt.Fprintln(os.Stderr, writeErr)
					os.Exit(1)
				}
			}
			encoded, _ := json.Marshal(report)
			fmt.Println(string(encoded))
			if err != nil || !report.Passed {
				os.Exit(1)
			}
			return
		}
	}
	if runVPNWorker != nil && runVPNWorker() {
		return
	}
	nsgo.Run(func(app *core.Scope) {
		nsgo.SetMainView(app, func(cx *core.Scope) core.Node {
			setNativeDataDir(cx.DataDir())
			nativeCfg, nativeErr := readNativeSettings()
			if nativeErr == nil {
				_ = applyNativeAppearance(cx, nativeCfg)
			}
			status := core.NewSignal(cx, "请选择本地 YAML 或完整配置订阅")
			initialSource := ""
			for _, arg := range os.Args[1:] {
				if link, err := parseImportDeepLink(arg); err == nil {
					initialSource = link
				}
			}
			source := core.NewSignal(cx, initialSource)
			script := core.NewSignal(cx, "")
			taskScript := core.NewSignal(cx, "")
			taskCron := core.NewSignal(cx, "")
			taskNumber := core.NewSignal(cx, "")
			taskList := core.NewSignal(cx, "")
			var scheduler taskScheduler
			subscribeScript := core.NewSignal(cx, "")
			profile := core.NewSignal(cx, "")
			runningProfile := core.NewSignal(cx, "")
			profileName := core.NewSignal(cx, "")
			exportPath := core.NewSignal(cx, "")
			profileNumber := core.NewSignal(cx, "")
			profileList := core.NewSignal(cx, "")
			var activeController func() (controller, error)
			var activeExit *atomic.Pointer[string]
			var activeTUN bool
			var activePath string
			groups := core.NewSignal(cx, "")
			httpPort := core.NewSignal(cx, "")
			socksPort := core.NewSignal(cx, "")
			mixedPort := core.NewSignal(cx, "")
			keepCore := core.NewSignal(cx, false)
			restartOnProfileChange := core.NewSignal(cx, false)
			autoStartCore := core.NewSignal(cx, false)
			autoStartTUN := core.NewSignal(cx, false)
			autoSystemProxy := core.NewSignal(cx, false)
			systemProxyKind := core.NewSignal(cx, "")
			systemProxyBypass := core.NewSignal(cx, "")
			outboundInterface := core.NewSignal(cx, "")
			tunDevice := core.NewSignal(cx, "")
			tunStack := core.NewSignal(cx, "")
			allowLAN := core.NewSignal(cx, "")
			mode := core.NewSignal(cx, "")
			closeOnChange := core.NewSignal(cx, false)
			group := core.NewSignal(cx, "")
			node := core.NewSignal(cx, "")
			testURL := core.NewSignal(cx, "")
			delayTimeout := core.NewSignal(cx, "3000")
			delayParallel := core.NewSignal(cx, "4")
			delayHideUnavailable := core.NewSignal(cx, false)
			delayResults := core.NewSignal(cx, "")
			connectionQuery := core.NewSignal(cx, "")
			connectionOrder := core.NewSignal(cx, "")
			connectionID := core.NewSignal(cx, "")
			connections := core.NewSignal(cx, "")
			logKeyword := core.NewSignal(cx, "")
			logs := core.NewSignal(cx, "")
			ruleName := core.NewSignal(cx, "")
			ruleURL := core.NewSignal(cx, "")
			ruleBehavior := core.NewSignal(cx, "domain")
			ruleFormat := core.NewSignal(cx, "yaml")
			ruleList := core.NewSignal(cx, "")
			rulePreview := core.NewSignal(cx, "")
			rulePolicy := core.NewSignal(cx, "DIRECT")
			pluginPath := core.NewSignal(cx, "")
			pluginName := core.NewSignal(cx, "")
			pluginNumber := core.NewSignal(cx, "")
			pluginHooks := core.NewSignal(cx, "")
			pluginList := core.NewSignal(cx, "")
			var busy, refreshPending bool
			var rulesPending []ruleSet
			var applyRules func()
			var showBackgroundRefresh func()
			var stopped atomic.Bool
			var kernel coreProcess
			var dnsLease systemDNSLease
			var desktopUI *desktopSession
			var nativeMenus *nativePluginMenuController
			var selectedPath atomic.Pointer[string]
			var runtimePath atomic.Pointer[string]
			var runningSnapshot atomic.Bool
			var cancelOperation context.CancelFunc
			app.Run(func() {
				app.OnQuit(func(quit context.Context) {
					stopped.Store(true)
					setPluginHostCallbacks(pluginHostCallbacks{})
					setPluginCompatCallbacks(pluginCompatCallbacks{})
					if cancelOperation != nil {
						cancelOperation()
					}
					scheduler.close()
					kernel.close()
					_ = dnsLease.restoreOnExit()
					_ = invokePluginLifecycle(quit, "onShutdown")
					_ = disposePluginRuntimes(quit)
				})
			})

			run := func(work func(context.Context) (string, error), done func(string)) {
				if busy {
					return
				}
				busy = true
				status.Set("处理中…")
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				cancelOperation = cancel
				go func() {
					defer cancel()
					result, err := work(ctx)
					cx.Post(func() {
						if stopped.Load() {
							return
						}
						busy = false
						cancelOperation = nil
						defer func() {
							if !busy && refreshPending {
								showBackgroundRefresh()
							} else if !busy && len(rulesPending) > 0 {
								applyRules()
							}
						}()
						if err != nil {
							status.Set(err.Error())
							return
						}
						done(result)
					})
				}()
			}
			var restartWindowsCore func()
			showProfileLibrary := func(library profileLibrary, message string, restart bool) {
				previous, current := profile.Get(), library.current()
				profile.Set(current)
				selectedPath.Store(&current)
				profileList.Set(library.summary())
				status.Set(message)
				if restart && runtime.GOOS == "windows" && restartOnProfileChange.Get() &&
					activeExit != nil && current != "" && previous != current {
					restartWindowsCore()
				}
			}
			showBackgroundRefresh = func() {
				if busy {
					refreshPending = true
					return
				}
				refreshPending = false
				var library profileLibrary
				run(func(context.Context) (string, error) {
					libraryMu.Lock()
					defer libraryMu.Unlock()
					var err error
					library, err = readLibrary()
					return "定时订阅刷新已结束", err
				}, func(message string) {
					showProfileLibrary(library, message, true)
				})
			}
			applyRules = func() {
				if busy {
					return
				}
				sets := rulesPending
				rulesPending = nil
				if runtime.GOOS == "windows" && restartOnProfileChange.Get() && activeExit != nil && profile.Get() == activePath && usesUpdatedRules(activePath, sets) {
					restartWindowsCore()
				}
			}
			scheduler.afterRuleSetsRefresh = func(sets []ruleSet) {
				cx.Post(func() {
					rulesPending = append(rulesPending, sets...)
					applyRules()
				})
			}
			scheduler.afterSubscriptionRefresh = func() { cx.Post(showBackgroundRefresh) }
			scheduler.afterTask = func(message string, notify bool) {
				if stopped.Load() {
					return
				}
				cx.Post(func() {
					if notify {
						_ = cx.ShowNotification(core.Notification{ID: "task-result", Title: "Stillwind 计划任务", Body: message}, nil)
					}
					taskList.Set(message)
				})
			}
			changeLibrary := func(change func(context.Context, *profileLibrary) error, message string) {
				var library profileLibrary
				run(func(ctx context.Context) (string, error) {
					var err error
					if change != nil {
						library, err = mutateProfileLibrary(ctx, change)
					} else {
						libraryMu.Lock()
						library, err = readLibrary()
						libraryMu.Unlock()
					}
					return message, err
				}, func(message string) {
					showProfileLibrary(library, message, change != nil)
				})
			}
			changeTasks := func(edit func([]scheduledTask) ([]scheduledTask, error)) {
				run(func(context.Context) (string, error) {
					return scheduler.change(edit)
				}, func(summary string) {
					taskList.Set(summary)
					status.Set("计划任务已刷新")
				})
			}
			go func() {
				summary, err := scheduler.change(nil)
				if err != nil {
					summary = err.Error()
				}
				cx.Post(func() { taskList.Set(summary) })
			}()
			moveTaskBy := func(delta int) {
				number := taskNumber.Get()
				changeTasks(func(tasks []scheduledTask) ([]scheduledTask, error) {
					return moveTask(tasks, number, delta)
				})
			}
			changePlugins := func(edit func(context.Context, *pluginLibrary) error) {
				run(func(ctx context.Context) (string, error) {
					store, err := openPluginLibrary()
					if err != nil {
						return "", err
					}
					if edit != nil {
						if err := edit(ctx, &store); err != nil {
							return "", err
						}
					}
					return store.summary(), nil
				}, func(summary string) {
					pluginList.Set(summary)
					if nativeMenus != nil {
						nativeMenus.refresh()
						if desktopUI != nil {
							desktopUI.menu()
						}
					}
					status.Set("插件列表已刷新")
				})
			}
			control := func(work func(context.Context, controller) (string, error), done func(string)) {
				getController := activeController
				run(func(ctx context.Context) (string, error) {
					if getController == nil {
						return "", errors.New("请先启动已导入的配置")
					}
					api, err := getController()
					if err != nil {
						return "", err
					}
					return work(ctx, api)
				}, done)
			}
			input := func(label string, value *core.Signal[string]) core.Node {
				return core.Input{
					Placeholder: tr(label), Value: value.Get, OnChange: value.Set,
					Style: core.Style{Padding: core.All(8)},
				}
			}
			action := func(label string, fn func()) core.Node {
				return core.Text{
					Content: tr(label), Role: core.RoleButton,
					Style:   core.Style{Padding: core.All(8)},
					OnPress: func(core.PressEvent) { fn() },
				}
			}
			saveRule := func(editing bool) {
				name, address, behavior, format := ruleName.Get(), ruleURL.Get(), ruleBehavior.Get(), ruleFormat.Get()
				run(func(ctx context.Context) (string, error) {
					set, err := newRuleSet(name, address, behavior, format)
					if err != nil {
						return "", err
					}
					return saveRuleSet(ctx, set, editing)
				}, func(summary string) {
					ruleList.Set(summary)
					rulePreview.Set("")
					status.Set("规则集已保存")
				})
			}
			changeRule := func(operation string) {
				name := ruleName.Get()
				run(func(context.Context) (string, error) {
					return updateRuleSets(func(sets []ruleSet) ([]ruleSet, error) {
						return editSavedRuleSet(sets, name, operation)
					})
				}, func(summary string) {
					ruleList.Set(summary)
					status.Set("规则集列表已更新")
				})
			}
			var monitor connectionMonitor
			var generation uint64
			var sampling bool
			autoRefresh := core.NewSignal(cx, false)
			showClosed := core.NewSignal(cx, false)
			fields := core.NewSignal(cx, "")
			speed := core.NewSignal(cx, "")
			detail := core.NewSignal(cx, "")
			resetMonitor := func() {
				generation++
				monitor = connectionMonitor{}
				speed.Set("")
				detail.Set("")
				connections.Set("")
			}
			renderConnections := func() {
				snapshot := monitor.current
				if showClosed.Get() {
					snapshot = monitor.history()
				}
				text, err := snapshot.render(connectionQuery.Get(), connectionOrder.Get(), fields.Get(), showClosed.Get())
				if err != nil {
					connections.Set(err.Error())
					return
				}
				connections.Set(text)
			}
			refreshConnections := func() {
				if sampling {
					return
				}
				if activeController == nil {
					status.Set("请先启动核心")
					return
				}
				sampling = true
				get, epoch := activeController, generation
				go func() {
					api, err := get()
					var snapshot controllerConnections
					if err == nil {
						snapshot, err = api.connections(context.Background())
					}
					at := time.Now()
					if stopped.Load() {
						return
					}
					cx.Post(func() {
						sampling = false
						if epoch != generation {
							return
						}
						if err != nil {
							connections.Set(err.Error())
							return
						}
						monitor.sample(snapshot, at)
						speed.Set(monitor.rates())
						renderConnections()
					})
				}()
			}
			logLevel := core.NewSignal(cx, "")
			liveLogs := core.NewSignal(cx, false)
			refreshLogs := func() {
				logs.Set(filterCoreLogs(kernel.logSnapshot(), logKeyword.Get(), logLevel.Get()))
			}
			var tick func()
			tick = func() {
				if stopped.Load() {
					return
				}
				if autoRefresh.Get() && activeController != nil {
					refreshConnections()
				}
				if liveLogs.Get() {
					refreshLogs()
				}
				time.AfterFunc(time.Second, func() {
					if !stopped.Load() {
						cx.Post(tick)
					}
				})
			}
			cx.Post(tick)
			emitPluginEvent := func(hook string) {
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					if err := invokePluginLifecycle(ctx, hook); err != nil && !stopped.Load() {
						cx.Post(func() { status.Set("插件事件失败：" + err.Error()) })
					}
				}()
			}
			clearActiveCore := func(message string) {
				runningSnapshot.Store(false)
				runtimePath.Store(nil)
				if runtime.GOOS == "windows" {
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						if err := dnsLease.restore(ctx); err != nil && !stopped.Load() {
							cx.Post(func() { status.Set("系统 DNS 恢复失败：" + err.Error()) })
						}
					}()
				}
				if runningProfile.Get() != "" {
					emitPluginEvent("onCoreStopped")
				}
				desktopUI.setCoreState(false)
				activePath = ""
				activeExit = nil
				activeTUN = false
				resetMonitor()
				activeController = nil
				runningProfile.Set("")
				connections.Set("")
				groups.Set("")
				status.Set(message)
			}
			startWindowsCore := func(ctx context.Context, path string, forceTUN, autoProxy bool, kind, bypass string, onExit func(string)) (string, error) {
				message, err := kernel.start(ctx, path, forceTUN, onExit)
				if err == nil && autoProxy {
					if proxyErr := kernel.enableSystemProxy(ctx, kind, bypass); proxyErr != nil {
						message += " · 系统代理启用失败：" + proxyErr.Error()
					} else {
						message += " · 系统代理已启用"
					}
				}
				return message, err
			}
			startKernel := func(forceTUN, autoProxy bool, kind, bypass string) {
				path := profile.Get()
				exit := new(atomic.Pointer[string])
				onExit := func(message string) {
					exit.Store(&message)
					cx.Post(func() {
						if activeExit == exit {
							clearActiveCore(message)
						}
					})
				}
				activate := func(message string) {
					if exited := exit.Load(); exited != nil {
						clearActiveCore(*exited)
						return
					}
					activePath = path
					runningSnapshot.Store(true)
					runtimePath.Store(&path)
					activeExit = exit
					activeTUN = forceTUN
					desktopUI.setCoreState(true)
					runningProfile.Set(filepath.Base(path))
					resetMonitor()
					if runtime.GOOS == "android" {
						activeController = sync.OnceValues(func() (controller, error) { return loadController(path) })
					} else {
						activeController = sync.OnceValues(func() (controller, error) { return kernel.runningController() })
					}
					groups.Set("")
					status.Set(message)
					emitPluginEvent("onCoreStarted")
				}
				if runtime.GOOS != "android" {
					run(func(ctx context.Context) (string, error) {
						return startWindowsCore(ctx, path, forceTUN, autoProxy, kind, bypass, onExit)
					}, activate)
					return
				}
				if busy || activeController != nil {
					return
				}
				if path == "" {
					status.Set("请先选中配置")
					return
				}
				run(func(ctx context.Context) (string, error) {
					return "Android VPN 配置预检查通过", kernel.validateProfile(ctx, path)
				}, func(string) {
					busy = true
					status.Set("正在启动 Android VPN…")
					cx.CallHost("stillwind.vpn.start", nil, func(result any, err error) {
						busy = false
						if err != nil {
							status.Set(err.Error())
							return
						}
						status.Set("正在等待 VPN 服务连接…")
					})
				})
			}
			startSelectedCore := func(forceTUN bool) {
				startKernel(forceTUN, autoSystemProxy.Get(), systemProxyKind.Get(), systemProxyBypass.Get())
			}
			restartWindowsCore = func() {
				path := profile.Get()
				forceTUN := activeTUN
				autoProxy, kind, bypass := autoSystemProxy.Get(), systemProxyKind.Get(), systemProxyBypass.Get()
				run(func(ctx context.Context) (string, error) {
					if err := kernel.validateProfile(ctx, path); err != nil {
						return "", err
					}
					if enabled, activeKind, activeBypass := kernel.systemProxySettings(); enabled {
						autoProxy, kind, bypass = true, activeKind, activeBypass
					}
					return "已停止旧核心，正在重新启动…", kernel.stop()
				}, func(message string) {
					clearActiveCore(message)
					startKernel(forceTUN, autoProxy, kind, bypass)
				})
			}
			stopSelectedCore := func() {
				if runtime.GOOS == "android" {
					cx.CallHost("stillwind.vpn.stop", nil, func(_ any, err error) {
						if err != nil {
							status.Set(err.Error())
						} else {
							clearActiveCore("正在断开 VPN…")
						}
					})
					return
				}
				run(func(ctx context.Context) (string, error) {
					if err := invokePluginLifecycle(ctx, "onBeforeCoreStop"); err != nil {
						return "", err
					}
					return "已停止", kernel.stop()
				}, clearActiveCore)
			}
			desktopUI = installDesktop(app, cx, desktopActions{
				TransformMenu: func(items []core.MenuItem, tray map[string]any) []core.MenuItem {
					if nativeMenus != nil {
						return nativeMenus.trayMenu(items, tray)
					}
					return items
				},
				Start: func() { startSelectedCore(false) }, Stop: stopSelectedCore, Restart: restartWindowsCore, TUN: func() { startSelectedCore(true) },
				ToggleProxy: func() {
					kind, bypass := systemProxyKind.Get(), systemProxyBypass.Get()
					run(func(ctx context.Context) (string, error) {
						enabled, _, _ := kernel.systemProxySettings()
						if enabled {
							return "已恢复系统代理", kernel.disableSystemProxy()
						}
						return "系统代理已启用", kernel.enableSystemProxy(ctx, kind, bypass)
					}, status.Set)
				},
				Mode: func(value string) {
					disconnect := closeOnChange.Get()
					control(func(ctx context.Context, api controller) (string, error) {
						if err := api.setMode(ctx, value); err != nil {
							return "", err
						}
						if disconnect {
							if err := api.closeAllConnections(ctx); err != nil {
								return "", err
							}
						}
						return "代理模式已更新", nil
					}, status.Set)
				},
				Menu: func() []core.MenuItem {
					store, err := openPluginLibrary()
					if err != nil {
						return nil
					}
					var items []core.MenuItem
					for index, plugin := range store.plugins {
						if plugin.Disabled {
							continue
						}
						number := strconv.Itoa(index + 1)
						items = append(items, core.MenuItem{Label: plugin.Name, OnSelect: func() {
							run(func(ctx context.Context) (string, error) {
								current, err := openPluginLibrary()
								if err != nil {
									return "", err
								}
								return current.run(ctx, number)
							}, status.Set)
						}})
					}
					if len(items) == 0 {
						return nil
					}
					return []core.MenuItem{{Label: "插件", Items: items}}
				}, Report: status.Set,
			})
			pluginUI := installPluginUI(app, cx, status, func() {
				if desktopUI != nil {
					desktopUI.showWindow()
				}
			})
			nativeMenus = installNativePluginMenus(app, cx, status, run, func(scope string) []any {
				path := profile.Get()
				switch scope {
				case "profiles", "subscribes":
					return []any{map[string]any{"id": profileNumber.Get(), "path": path, "name": profileName.Get(), "url": source.Get()}}
				case "rulesets":
					return []any{map[string]any{"name": ruleName.Get(), "url": ruleURL.Get()}}
				case "plugins":
					return []any{map[string]any{"number": pluginNumber.Get()}}
				case "scheduledtasks":
					return []any{map[string]any{"number": taskNumber.Get()}}
				case "connections":
					return []any{map[string]any{"id": connectionID.Get(), "details": detail.Get()}}
				}
				return nil
			}, func(tray map[string]any) {
				if desktopUI != nil {
					if text, ok := tray["tooltip"].(string); ok {
						desktopUI.tray.SetTooltip(text)
					}
				}
			})
			if desktopUI != nil {
				desktopUI.menu()
			}
			setPluginCompatCallbacks(pluginCompatCallbacks{
				Environment: func() (map[string]any, error) {
					return map[string]any{"appVersion": appVersion, "revision": appRevision, "vpn": runningSnapshot.Load()}, nil
				},
				GetSystemProxy: currentSystemProxy, GetSystemProxyBypass: currentSystemProxyBypass,
				SetSystemProxy: func(ctx context.Context, on bool, server, kind, bypass string, services []string) error {
					return applyApplicationSystemProxy(ctx, &kernel, on, server, kind, bypass, services)
				},
				SetSystemDNS: func(ctx context.Context, servers string, services []string) error {
					return applyApplicationDNS(ctx, &dnsLease, servers, services)
				},
				ControllerPath: func() string {
					if runtime.GOOS == "windows" {
						return kernel.controllerProfile()
					}
					if path := runtimePath.Load(); path != nil {
						return *path
					}
					if path := selectedPath.Load(); path != nil {
						return *path
					}
					return ""
				},
				KernelState: func() (map[string]any, error) {
					path := ""
					if value := runtimePath.Load(); value != nil {
						path = *value
					}
					return map[string]any{"running": runningSnapshot.Load(), "profile": path}, nil
				},
				KernelAction: func(ctx context.Context, action string, arg any) (any, error) {
					if runtime.GOOS == "android" {
						method := "stillwind.vpn.start"
						if action == "stopCore" {
							method = "stillwind.vpn.stop"
						} else if action == "restartCore" {
							method = "stillwind.vpn.restart"
						}
						if action != "startCore" && action != "stopCore" && action != "restartCore" {
							return nil, errors.New("未知核心操作")
						}
						return callNativeHost(ctx, cx, method, nil)
					}
					if action == "stopCore" {
						err := kernel.stop()
						if err == nil {
							cx.Post(func() { clearActiveCore("插件已停止核心") })
						}
						return nil, err
					}
					if action != "startCore" && action != "restartCore" {
						return nil, errors.New("未知核心操作")
					}
					if action == "restartCore" {
						if err := kernel.stop(); err != nil {
							return nil, err
						}
					}
					libraryMu.Lock()
					library, err := readLibrary()
					libraryMu.Unlock()
					if err != nil {
						return nil, err
					}
					path := library.current()
					settings, err := readConnectionSettings()
					if err != nil {
						return nil, err
					}
					message, err := startWindowsCore(ctx, path, settings.ForceTUN, settings.SystemProxy, settings.ProxyKind, settings.ProxyBypass, func(message string) { cx.Post(func() { clearActiveCore(message) }) })
					if err != nil {
						return nil, err
					}
					cx.Post(func() {
						activePath = path
						runningProfile.Set(filepath.Base(path))
						activeController = sync.OnceValues(func() (controller, error) { return kernel.runningController() })
						runningSnapshot.Store(true)
						runtimePath.Store(&path)
						desktopUI.setCoreState(true)
						status.Set(message)
						emitPluginEvent("onCoreStarted")
					})
					return message, nil
				},
				AppAction: func(ctx context.Context, action string, arg any) (any, error) {
					switch action {
					case "ExitApp":
						cx.Post(func() { app.Quit() })
					case "UpdateTray", "UpdateTrayMenus", "UpdateTrayAndMenus":
						encoded, _ := json.Marshal(arg)
						var args []json.RawMessage
						if json.Unmarshal(encoded, &args) != nil {
							return nil, errors.New("托盘参数必须是数组")
						}
						var tray map[string]any
						var rows []map[string]any
						if action != "UpdateTrayMenus" {
							if len(args) == 0 || json.Unmarshal(args[0], &tray) != nil {
								return nil, errors.New("托盘参数无效")
							}
						}
						if action != "UpdateTray" {
							index := 0
							if action == "UpdateTrayAndMenus" {
								index = 1
							}
							if len(args) <= index || json.Unmarshal(args[index], &rows) != nil {
								return nil, errors.New("托盘菜单参数无效")
							}
						}
						cx.Post(func() {
							if desktopUI != nil {
								if title, ok := tray["title"].(string); ok {
									desktopUI.tray.SetTooltip(title)
								}
								if tooltip, ok := tray["tooltip"].(string); ok {
									desktopUI.tray.SetTooltip(tooltip)
								}
								if icon, ok := tray["icon"].(string); ok {
									if bytes, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(icon, "data:image/png;base64,")); err == nil && len(bytes) <= 1048576 {
										desktopUI.tray.SetIcon(bytes, false)
									}
								}
								if rows != nil {
									nativeMenus.setDirect(rows)
								}
								desktopUI.menu()
							}
						})
					default:
						return nil, errors.New("未知应用操作")
					}
					return nil, nil
				},
			})
			cx.Post(func() {
				var library profileLibrary
				var settings connectionSettings
				var settingsErr error
				run(func(ctx context.Context) (string, error) {
					libraryMu.Lock()
					var err error
					library, err = readLibrary()
					libraryMu.Unlock()
					if err == nil {
						err = invokePluginLifecycle(ctx, "onStartup")
					}
					if runtime.GOOS == "windows" {
						settings, settingsErr = readConnectionSettings()
					}
					return "请选择或导入配置", err
				}, func(message string) {
					profile.Set(library.current())
					path := library.current()
					selectedPath.Store(&path)
					profileList.Set(library.summary())
					if settingsErr != nil {
						status.Set("无法读取启动设置：" + settingsErr.Error())
						return
					}
					status.Set(message)
					emitPluginEvent("onReady")
					if runtime.GOOS == "windows" {
						autoStartCore.Set(settings.StartCore)
						keepCore.Set(settings.KeepCore)
						restartOnProfileChange.Set(settings.RestartOnProfileChange)
						autoStartTUN.Set(settings.ForceTUN)
						autoSystemProxy.Set(settings.SystemProxy)
						systemProxyKind.Set(settings.ProxyKind)
						systemProxyBypass.Set(settings.ProxyBypass)
						if settings.StartCore && library.current() != "" {
							time.AfterFunc(desktopUI.startupDelay(), func() {
								if !stopped.Load() {
									cx.Post(func() { startSelectedCore(settings.ForceTUN) })
								}
							})
						}
					}
				})
			})
			if runtime.GOOS == "android" {
				var last string
				var poll func()
				poll = func() {
					if stopped.Load() {
						return
					}
					cx.CallHost("stillwind.import.pending", nil, func(value any, err error) {
						if err == nil {
							if text, ok := value.(string); ok && text != "" {
								if link, err := parseImportDeepLink(text); err == nil {
									source.Set(link)
									status.Set("已接收订阅链接，可导入配置")
								} else {
									status.Set(err.Error())
								}
							}
						}
					})
					cx.CallHost("stillwind.vpn.state", nil, func(value any, err error) {
						if stopped.Load() {
							return
						}
						snapshot, _ := value.(string)
						if err == nil && snapshot != last {
							last = snapshot
							_, path, _ := strings.Cut(snapshot, "|")
							switch path {
							case "":
								clearActiveCore("Android VPN 已断开")
							case "starting":
								status.Set("Android VPN 正在连接…")
							case "failed":
								clearActiveCore("VPN 启动失败，请检查授权和选中配置")
							default:
								resetMonitor()
								activeController = sync.OnceValues(func() (controller, error) { return loadController(path) })
								runningSnapshot.Store(true)
								runtimePath.Store(&path)
								runningProfile.Set(filepath.Base(path))
								groups.Set("")
								connections.Set("")
								status.Set("Android VPN 已连接")
							}
						}
						time.AfterFunc(time.Second, func() {
							if !stopped.Load() {
								cx.Post(poll)
							}
						})
					})
				}
				cx.Post(poll)
			}
			groupFilter := core.NewSignal(cx, "")
			groupColumns := core.NewSignal(cx, "2")
			compactGroups := core.NewSignal(cx, false)
			providerName := core.NewSignal(cx, "")
			providers := core.NewSignal(cx, "")
			showProviders := func(kind string, update bool) {
				name := ""
				if update {
					name = strings.TrimSpace(providerName.Get())
					if name == "" {
						status.Set("请输入 Provider 名称")
						return
					}
				}
				control(func(ctx context.Context, api controller) (string, error) {
					return api.providers(ctx, kind, name)
				}, func(text string) {
					providers.Set(text)
					status.Set("Provider 已刷新")
				})
			}
			editSelected := func(label string, fn func(*yaml.Node) error) {
				path := profile.Get()
				changeLibrary(func(_ context.Context, library *profileLibrary) error {
					return library.editCopy(path, label, fn)
				}, "已创建并选中配置副本："+label)
			}
			matchType := core.NewSignal(cx, "DOMAIN")
			matchText := core.NewSignal(cx, "")
			matchNumber := core.NewSignal(cx, "")
			editRouting := func(action string) {
				kind, value, policy := matchType.Get(), matchText.Get(), rulePolicy.Get()
				number := strings.TrimSpace(matchNumber.Get())
				editSelected("分流规则", func(root *yaml.Node) error {
					var line string
					if action == "insert" || action == "replace" {
						var err error
						line, err = buildRule(kind, value, policy)
						if err != nil {
							return err
						}
					}
					return editRule(root, number, action, line)
				})
			}
			groupType := core.NewSignal(cx, "select")
			groupMembers := core.NewSignal(cx, "")
			groupInterval := core.NewSignal(cx, "300")
			subscriptionRequest := core.NewSignal(cx, "")
			profileNodeName := core.NewSignal(cx, "")
			profileNodes := core.NewSignal(cx, "")
			updateProfileNode := func(action string) {
				name, path := profileNodeName.Get(), profile.Get()
				apply := func(text string) {
					changeLibrary(func(_ context.Context, library *profileLibrary) error {
						return library.editCopy(path, "节点编辑", func(root *yaml.Node) error {
							return editProxyNode(root, name, action, text)
						})
					}, "已创建并选中节点编辑副本")
				}
				if action == "delete" {
					apply("")
					return
				}
				cx.ReadClipboard(apply)
			}
			catalogQuery := core.NewSignal(cx, "")
			catalogID := core.NewSignal(cx, "")
			catalogOutput := core.NewSignal(cx, "")
			pluginCatalogSource := core.NewSignal(cx, defaultPluginCatalogURL)
			pluginCatalogQuery := core.NewSignal(cx, "")
			pluginCatalogID := core.NewSignal(cx, "")
			pluginCatalogOutput := core.NewSignal(cx, "")
			page := core.Stack{
				Style: core.Style{FlexGrow: 1, Padding: core.All(24), Gap: 10},
				Children: []core.Node{
					core.Text{Content: "Stillwind", Style: core.Style{FontSize: 28}},
					core.Input{
						Placeholder: "YAML 文件路径或订阅 URL", Value: source.Get,
						OnChange: source.Set,
						Style:    core.Style{Padding: core.All(8)},
						TestID:   "profile-source",
					},
					core.Input{
						Placeholder: "可选 onGenerate JavaScript 文件路径", Value: script.Get,
						OnChange: script.Set,
						Style:    core.Style{Padding: core.All(8)},
					},
					input("可选 onSubscribe JavaScript 文件路径", subscribeScript),
					input("可选配置名称", profileName),
					input("订阅请求 JSON（UserAgent、Method、Timeout、Direct、ProxyURL、Headers、Body、UsageOverride）", subscriptionRequest),
					action("保存请求参数并更新选中订阅", func() {
						options, err := parseSubscriptionOptions(subscriptionRequest.Get())
						if err != nil {
							status.Set(err.Error())
							return
						}
						changeLibrary(func(ctx context.Context, library *profileLibrary) error {
							entry, err := library.selectedSubscription()
							if err != nil {
								return err
							}
							entry.Options = options
							return library.refresh(ctx)
						}, "已保存请求参数并下载订阅")
					}),
					action("导入配置", func() {
						sourceText, hook, subscriptionHook, name := source.Get(), script.Get(), subscribeScript.Get(), profileName.Get()
						requestText := subscriptionRequest.Get()
						changeLibrary(func(ctx context.Context, library *profileLibrary) error {
							if !isSubscriptionSource(sourceText) {
								return library.add(ctx, sourceText, hook, subscriptionHook, name)
							}
							options, err := parseSubscriptionOptions(requestText)
							if err != nil {
								return err
							}
							return library.addWithOptions(ctx, sourceText, hook, subscriptionHook, name, options)
						}, "已导入并选中配置")
					}),
					action("从剪贴板导入 YAML", func() {
						hook, name := script.Get(), profileName.Get()
						cx.ReadClipboard(func(text string) {
							if strings.TrimSpace(text) == "" {
								status.Set("剪贴板没有 YAML 文本")
								return
							}
							changeLibrary(func(ctx context.Context, library *profileLibrary) error {
								return library.addClipboard(ctx, text, hook, name)
							}, "已从剪贴板导入并选中配置")
						})
					}),
					core.Text{ContentFunc: profileList.Get, Style: core.Style{}},
					input("配置编号", profileNumber),
					action("选中配置", func() {
						number := profileNumber.Get()
						changeLibrary(func(_ context.Context, library *profileLibrary) error {
							return library.selectNumber(number)
						}, "已选中配置，下次启动时生效")
					}),
					action("按配置名称重命名选中项", func() {
						name := profileName.Get()
						changeLibrary(func(_ context.Context, library *profileLibrary) error {
							return library.renameCurrent(name)
						}, "已重命名配置")
					}),
					action("复制选中的配置", func() {
						name := profileName.Get()
						changeLibrary(func(_ context.Context, library *profileLibrary) error {
							return library.duplicateCurrent(name)
						}, "已复制并选中新配置")
					}),
					action("上移选中的配置", func() {
						changeLibrary(func(_ context.Context, library *profileLibrary) error {
							return library.moveCurrent(-1)
						}, "已上移配置")
					}),
					action("下移选中的配置", func() {
						changeLibrary(func(_ context.Context, library *profileLibrary) error {
							return library.moveCurrent(1)
						}, "已下移配置")
					}),
					action("刷新已保存的配置列表", func() {
						changeLibrary(nil, "配置列表已刷新")
					}),
					action("暂停或恢复选中订阅的批量刷新", func() {
						changeLibrary(func(_ context.Context, library *profileLibrary) error {
							entry, err := library.selectedSubscription()
							if err != nil {
								return err
							}
							entry.SubscriptionPaused = !entry.SubscriptionPaused
							return nil
						}, "已切换订阅的批量刷新状态")
					}),
					action("打开选中订阅的官网", func() {
						run(func(context.Context) (string, error) {
							libraryMu.Lock()
							defer libraryMu.Unlock()
							library, err := readLibrary()
							if err != nil {
								return "", err
							}
							entry, err := library.selectedSubscription()
							if err != nil {
								return "", err
							}
							if entry.Stats.Website == "" {
								return "", errors.New("订阅未提供官网链接")
							}
							return entry.Stats.Website, nil
						}, func(website string) {
							if !isSubscriptionSource(website) {
								status.Set("订阅官网链接无效")
								return
							}
							cx.OpenURL(website, func(opened bool) {
								if !opened {
									status.Set("无法打开订阅官网")
								}
							})
						})
					}),
					action("复制选中订阅的链接", func() {
						run(func(context.Context) (string, error) {
							libraryMu.Lock()
							defer libraryMu.Unlock()
							library, err := readLibrary()
							if err != nil {
								return "", err
							}
							entry, err := library.selectedSubscription()
							if err != nil {
								return "", err
							}
							return strings.TrimSpace(entry.Source), nil
						}, func(link string) {
							cx.SetClipboard(link)
							status.Set("订阅链接已复制")
						})
					}),
					action("用上方 URL 更新选中订阅的来源", func() {
						link := strings.TrimSpace(source.Get())
						changeLibrary(func(ctx context.Context, library *profileLibrary) error {
							entry, err := library.selectedSubscription()
							if err != nil {
								return err
							}
							if !isSubscriptionSource(link) {
								return errors.New("请输入有效的 HTTP(S) 订阅 URL")
							}
							if entry.Source != link {
								entry.Options = subscriptionOptions{}
							}
							entry.Source = link
							return library.refresh(ctx)
						}, "已更新订阅来源，下次启动时生效")
					}),
					action("更新选中的订阅", func() {
						changeLibrary(func(ctx context.Context, library *profileLibrary) error {
							return library.refresh(ctx)
						}, "已下载订阅，下次启动时生效")
					}),
					action("更新全部订阅", func() {
						var library profileLibrary
						run(func(ctx context.Context) (string, error) {
							message, err := refreshSubscriptions(ctx)
							if err != nil {
								return "", err
							}
							libraryMu.Lock()
							defer libraryMu.Unlock()
							library, err = readLibrary()
							return message, err
						}, func(message string) {
							showProfileLibrary(library, message, true)
						})
					}),
					action("从列表移除选中的配置", func() {
						changeLibrary(func(_ context.Context, library *profileLibrary) error {
							return library.forgetCurrent()
						}, "已从列表移除")
					}),
					input("导出 YAML 的绝对路径", exportPath),
					action("查看选中配置的内联节点", func() {
						path := profile.Get()
						profileNodes.Set("")
						run(func(context.Context) (string, error) {
							return profileProxyNames(path)
						}, profileNodes.Set)
					}),
					core.Text{ContentFunc: profileNodes.Get, Style: core.Style{}},
					input("要替换或删除的内联节点名称", profileNodeName),
					action("从剪贴板 YAML 添加节点", func() { updateProfileNode("add") }),
					action("用剪贴板 YAML 替换节点", func() { updateProfileNode("replace") }),
					action("删除指定内联节点", func() { updateProfileNode("delete") }),
					action("导出选中的配置", func() {
						path, destination := profile.Get(), exportPath.Get()
						run(func(context.Context) (string, error) {
							return "已导出 YAML", exportProfile(path, destination)
						}, status.Set)
					}),
					action("复制选中配置的 YAML 到剪贴板", func() {
						path := profile.Get()
						run(func(context.Context) (string, error) {
							if path == "" {
								return "", errors.New("请先选中配置")
							}
							data, err := readProfileBytes(path)
							return string(data), err
						}, func(text string) {
							cx.SetClipboard(text)
							status.Set("已复制选中配置的 YAML")
						})
					}),
					action("用剪贴板 YAML 更新选中的配置", func() {
						path := profile.Get()
						cx.ReadClipboard(func(text string) {
							var library profileLibrary
							run(func(context.Context) (string, error) {
								libraryMu.Lock()
								defer libraryMu.Unlock()
								var err error
								library, err = readLibrary()
								if err != nil {
									return "", err
								}
								return "已保存 YAML，下次启动时生效", library.replaceCurrentYAML(path, text)
							}, func(message string) {
								showProfileLibrary(library, message, true)
							})
						})
					}),
					core.Text{ContentFunc: func() string {
						if name := runningProfile.Get(); name != "" {
							return "运行中的配置：" + name
						}
						return "核心未运行"
					}, Style: core.Style{}},
					action("将剪贴板 YAML 混入配置副本（递归合并映射，替换列表）", func() {
						expected := profile.Get()
						cx.ReadClipboard(func(text string) {
							if profile.Get() != expected {
								status.Set("配置已切换，请重新混入")
								return
							}
							editSelected("混入", func(root *yaml.Node) error {
								patch, err := parseProfileYAML([]byte(text))
								if err != nil {
									return err
								}
								return mergeSettings(root, patch.Content[0], 0)
							})
						})
					}),
					core.Text{Content: "连接与控制器", TestID: "section:controller"},
					action("启动核心", func() { startSelectedCore(false) }),
					action("停止核心", func() {
						if runtime.GOOS == "android" {
							cx.CallHost("stillwind.vpn.stop", nil, func(_ any, err error) {
								if err != nil {
									status.Set(err.Error())
									return
								}
								clearActiveCore("正在断开 VPN…")
							})
							return
						}
						run(func(context.Context) (string, error) {
							return "已停止", kernel.stop()
						}, clearActiveCore)
					}),
					base.Checkbox{
						Label:   "切换模式或节点后断开相关连接",
						Checked: closeOnChange.Get, OnChange: closeOnChange.Set,
					},
					input("运行时 HTTP 端口（留空保留，0 关闭）", httpPort),
					input("运行时 SOCKS 端口（留空保留，0 关闭）", socksPort),
					input("运行时混合端口（留空保留，0 关闭）", mixedPort),
					input("运行时允许局域网访问（true / false）", allowLAN),
					action("应用 Mihomo 运行时端口与局域网设置", func() {
						httpValue, socksValue, mixedValue, lan := httpPort.Get(), socksPort.Get(), mixedPort.Get(), allowLAN.Get()
						control(func(ctx context.Context, api controller) (string, error) {
							return "运行时设置已提交", api.patchPorts(ctx, httpValue, socksValue, mixedValue, lan)
						}, status.Set)
					}),
					input("运行时出站接口（auto 自动选择）", outboundInterface),
					action("应用运行时出站接口", func() {
						outbound := outboundInterface.Get()
						control(func(ctx context.Context, api controller) (string, error) {
							return "已提交出站接口设置", api.patchNetwork(ctx, outbound, "", "")
						}, status.Set)
					}),
					action("查看运行中的 Mihomo 版本", func() {
						control(func(ctx context.Context, api controller) (string, error) {
							version, err := api.version(ctx)
							return "Mihomo " + version, err
						}, status.Set)
					}),
					action("更新 Mihomo GEO 数据", func() {
						control(func(ctx context.Context, api controller) (string, error) {
							return "GEO 数据已更新", api.updateGEO(ctx)
						}, status.Set)
					}),
					input("代理模式（rule / global / direct）", mode),
					action("应用代理模式", func() {
						value := strings.ToLower(strings.TrimSpace(mode.Get()))
						disconnect := closeOnChange.Get()
						control(func(ctx context.Context, api controller) (string, error) {
							if err := api.setMode(ctx, value); err != nil {
								return "", err
							}
							if disconnect {
								if err := api.closeAllConnections(ctx); err != nil {
									return "代理模式已更新，断开连接失败：" + err.Error(), nil
								}
							}
							return "代理模式已更新", nil
						}, func(message string) {
							connections.Set("")
							status.Set(message)
						})
					}),
					input("策略组类型 select / url-test / fallback / load-balance", groupType),
					input("策略组成员名称，以英文逗号分隔", groupMembers),
					input("健康检查间隔（秒）", groupInterval),
					input("代理组名称", group),
					input("节点名称", node),
					action("切换节点", func() {
						groupName, nodeName := group.Get(), node.Get()
						disconnect := closeOnChange.Get()
						control(func(ctx context.Context, api controller) (string, error) {
							if err := api.selectProxy(ctx, groupName, nodeName); err != nil {
								return "", err
							}
							if disconnect {
								if err := api.closeGroupConnections(ctx, groupName); err != nil {
									return "节点已切换，断开相关连接失败：" + err.Error(), nil
								}
							}
							return "节点已切换", nil
						}, func(message string) {
							connections.Set("")
							groups.Set("")
							status.Set(message)
						})
					}),
					action("取消代理组固定选中", func() {
						groupName := group.Get()
						control(func(ctx context.Context, api controller) (string, error) {
							return "已取消代理组固定选中", api.resetProxySelection(ctx, groupName)
						}, func(message string) {
							groups.Set("")
							status.Set(message)
						})
					}),
					input("按组名筛选", groupFilter),
					input("每行成员数（1–6）", groupColumns),
					base.Checkbox{Label: "折叠所有组成员", Checked: compactGroups.Get, OnChange: compactGroups.Set},
					action("刷新代理组", func() {
						filter, compact := groupFilter.Get(), compactGroups.Get()
						columns, _ := strconv.Atoi(strings.TrimSpace(groupColumns.Get()))
						control(func(ctx context.Context, api controller) (string, error) {
							return api.groupView(ctx, filter, columns, compact)
						}, func(summary string) {
							groups.Set(summary)
							status.Set("代理组已刷新")
						})
					}),
					core.Text{ContentFunc: groups.Get, Style: core.Style{FontSize: 14}},
					input("运行中的 Provider 名称", providerName),
					action("查看节点 Provider", func() { showProviders("proxies", false) }),
					action("更新指定节点 Provider", func() { showProviders("proxies", true) }),
					action("查看规则 Provider", func() { showProviders("rules", false) }),
					action("更新指定规则 Provider", func() { showProviders("rules", true) }),
					core.Text{ContentFunc: providers.Get, Style: core.Style{}},
					input("可选测速 URL", testURL),
					action("在配置副本新增或替换同名策略组", func() {
						name, kind, members := group.Get(), groupType.Get(), groupMembers.Get()
						target, interval := testURL.Get(), groupInterval.Get()
						editSelected("策略组", func(root *yaml.Node) error {
							return upsertGroup(root, name, kind, members, target, interval)
						})
					}),
					action("测试指定节点延迟", func() {
						name, target := node.Get(), testURL.Get()
						timeout, _ := strconv.Atoi(strings.TrimSpace(delayTimeout.Get()))
						control(func(ctx context.Context, api controller) (string, error) {
							return api.timedDelay(ctx, name, target, timeout)
						}, status.Set)
					}),
					input("测速每个节点的超时（毫秒）", delayTimeout),
					input("批量测速并发数", delayParallel),
					base.Checkbox{
						Label:   "隐藏不可用节点",
						Checked: delayHideUnavailable.Get, OnChange: delayHideUnavailable.Set,
					},
					action("测试代理组成员延迟", func() {
						name, target, hide := group.Get(), testURL.Get(), delayHideUnavailable.Get()
						timeout, timeoutErr := strconv.Atoi(strings.TrimSpace(delayTimeout.Get()))
						parallel, parallelErr := strconv.Atoi(strings.TrimSpace(delayParallel.Get()))
						if timeoutErr != nil || parallelErr != nil {
							status.Set("测速超时和并发数需要填写整数")
							return
						}
						control(func(ctx context.Context, api controller) (string, error) {
							return api.groupDelays(ctx, name, target, timeout, parallel, hide)
						}, func(results string) {
							delayResults.Set(results)
							status.Set("批量测速已结束")
						})
					}),
					core.Text{ContentFunc: delayResults.Get, Style: core.Style{}},
					input("搜索活动连接（域名 / IP / 进程 / 规则）", connectionQuery),
					input("连接排序（upload / download，留空使用核心顺序）", connectionOrder),
					input("连接列及顺序：id host rule process ip network chain upload download", fields),
					base.Checkbox{Label: "每秒采样连接和流量（取消勾选即暂停）", Checked: autoRefresh.Get, OnChange: autoRefresh.Set},
					base.Checkbox{Label: "显示最近关闭的连接", Checked: showClosed.Get, OnChange: func(value bool) {
						showClosed.Set(value)
						renderConnections()
					}},
					action("刷新连接概览", refreshConnections),
					action("清空已关闭记录", func() {
						monitor.closed = nil
						detail.Set("")
						renderConnections()
					}),
					core.Text{ContentFunc: speed.Get, Style: core.Style{FontSize: 13}},
					core.Text{ContentFunc: connections.Get, Style: core.Style{FontSize: 14}},
					input("连接 ID", connectionID),
					action("查看指定连接的详情", func() {
						id := strings.TrimSpace(connectionID.Get())
						if showClosed.Get() {
							text, err := monitor.history().details(id)
							if err != nil {
								status.Set(err.Error())
								return
							}
							detail.Set(text)
							return
						}
						epoch := generation
						control(func(ctx context.Context, api controller) (string, error) {
							return api.connectionDetails(ctx, id)
						}, func(text string) {
							if epoch == generation {
								detail.Set(text)
							}
						})
					}),
					core.Text{ContentFunc: detail.Get, Style: core.Style{FontSize: 14}},
					input("分流类型 DOMAIN / DOMAIN-SUFFIX / IP-CIDR / PROCESS-NAME / GEOIP / GEOSITE 等", matchType),
					action("从指定连接提取条件", func() {
						rows := monitor.current
						if showClosed.Get() {
							rows = monitor.history()
						}
						value, err := ruleFromConnection(rows, connectionID.Get(), strings.ToUpper(strings.TrimSpace(matchType.Get())))
						if err != nil {
							status.Set(err.Error())
							return
						}
						matchText.Set(value)
						status.Set("请核对条件和目标策略后添加")
					}),
					input("条件值（域名、IP、进程或规则集名称）", matchText),
					input("目标策略 DIRECT / REJECT / 代理组名称", rulePolicy),
					input("规则序号，插入时留空置顶", matchNumber),
					action("预览从指定序号开始的 50 条规则", func() {
						path, start := profile.Get(), matchNumber.Get()
						run(func(context.Context) (string, error) {
							return previewRouting(path, start)
						}, rulePreview.Set)
					}),
					core.Text{ContentFunc: rulePreview.Get, Style: core.Style{}},
					action("插入规则并生成副本", func() { editRouting("insert") }),
					action("替换规则并生成副本", func() { editRouting("replace") }),
					action("上移规则并生成副本", func() { editRouting("up") }),
					action("下移规则并生成副本", func() { editRouting("down") }),
					action("删除规则并生成副本", func() { editRouting("delete") }),
					action("关闭指定连接", func() {
						id := connectionID.Get()
						control(func(ctx context.Context, api controller) (string, error) {
							return "连接已关闭", api.closeConnection(ctx, id)
						}, func(message string) {
							connections.Set("")
							status.Set(message)
						})
					}),
					action("关闭全部连接", func() {
						control(func(ctx context.Context, api controller) (string, error) {
							return "已关闭全部连接", api.closeAllConnections(ctx)
						}, func(message string) {
							connections.Set("")
							status.Set(message)
						})
					}),
					core.Text{Content: "计划任务", TestID: "section:tasks"},
					input("本地任务 JavaScript 文件路径", taskScript),
					action("运行 JavaScript 任务", func() {
						path := taskScript.Get()
						run(func(ctx context.Context) (string, error) {
							return runTaskScript(ctx, path)
						}, status.Set)
					}),
					input("六段 Cron（秒 分 时 日 月 星期）", taskCron),
					action("添加 JavaScript 计划任务", func() {
						path, expression := taskScript.Get(), taskCron.Get()
						changeTasks(func(tasks []scheduledTask) ([]scheduledTask, error) {
							return appendTask(tasks, path, expression, false)
						})
					}),
					action("定时更新全部订阅", func() {
						expression := taskCron.Get()
						changeTasks(func(tasks []scheduledTask) ([]scheduledTask, error) {
							return appendTask(tasks, "", expression, true)
						})
					}),
					action("定时更新全部启用的规则集", func() {
						expression := taskCron.Get()
						changeTasks(func(tasks []scheduledTask) ([]scheduledTask, error) {
							return appendRuleRefreshTask(tasks, expression)
						})
					}),
					action("刷新计划任务和最近结果", func() { changeTasks(nil) }),
					core.Text{ContentFunc: taskList.Get, Style: core.Style{}},
					input("计划任务编号", taskNumber),
					action("立即运行指定计划任务", func() {
						number := taskNumber.Get()
						run(func(ctx context.Context) (string, error) {
							return scheduler.runNumber(ctx, number)
						}, status.Set)
					}),
					action("更新指定任务的脚本和 Cron", func() {
						number, path, expression := taskNumber.Get(), taskScript.Get(), taskCron.Get()
						changeTasks(func(tasks []scheduledTask) ([]scheduledTask, error) {
							return editTask(tasks, number, path, expression)
						})
					}),
					action("上移计划任务", func() { moveTaskBy(-1) }),
					action("下移计划任务", func() { moveTaskBy(1) }),
					action("切换计划任务启用状态", func() {
						number := taskNumber.Get()
						changeTasks(func(tasks []scheduledTask) ([]scheduledTask, error) {
							return changeTaskNumber(tasks, number, false)
						})
					}),
					action("删除计划任务", func() {
						number := taskNumber.Get()
						changeTasks(func(tasks []scheduledTask) ([]scheduledTask, error) {
							return changeTaskNumber(tasks, number, true)
						})
					}),
					core.Text{Content: "规则集", TestID: "section:rules"},
					input("规则集中心搜索", catalogQuery),
					action("更新规则集中心索引", func() { run(refreshRuleCatalog, catalogOutput.Set) }),
					action("搜索已缓存的规则集中心索引", func() {
						query := catalogQuery.Get()
						run(func(context.Context) (string, error) {
							catalog, err := readRuleCatalog()
							if errors.Is(err, os.ErrNotExist) {
								return "", errors.New("请先更新规则集中心索引")
							}
							if err != nil {
								return "", err
							}
							return catalog.search(query), nil
						}, catalogOutput.Set)
					}),
					core.Text{ContentFunc: catalogOutput.Get, Style: core.Style{}},
					input("要导入的中心条目，例如 geosite:cn", catalogID),
					action("按下方规则格式导入中心条目", func() {
						id, format := catalogID.Get(), ruleFormat.Get()
						run(func(ctx context.Context) (string, error) {
							catalog, err := readRuleCatalog()
							if err != nil {
								return "", err
							}
							set, err := catalog.ruleSet(id, format)
							if err != nil {
								return "", err
							}
							return saveRuleSet(ctx, set, false)
						}, func(summary string) {
							ruleList.Set(summary)
							status.Set("已导入规则集中心条目")
						})
					}),
					input("规则集名称", ruleName),
					input("规则集本地路径或 URL", ruleURL),
					input("规则行为（domain / ipcidr / classical）", ruleBehavior),
					input("规则格式（yaml / mrs）", ruleFormat),
					action("新增规则集并下载", func() { saveRule(false) }),
					action("编辑同名规则集并下载", func() { saveRule(true) }),
					action("刷新规则集列表", func() {
						run(func(context.Context) (string, error) {
							return updateRuleSets(nil)
						}, ruleList.Set)
					}),
					action("按名称更新规则集", func() {
						name := ruleName.Get()
						run(func(ctx context.Context) (string, error) {
							set, err := findRuleSet(name)
							if err != nil {
								return "", err
							}
							if err := set.download(ctx); err != nil {
								return "", err
							}
							scheduler.afterRuleSetsRefresh([]ruleSet{set})
							return "规则集已更新", nil
						}, status.Set)
					}),
					action("更新全部启用的规则集", func() {
						run(func(ctx context.Context) (string, error) {
							return refreshRuleSets(ctx, scheduler.afterRuleSetsRefresh)
						}, status.Set)
					}),
					action("下移指定规则集", func() { changeRule("down") }),
					action("切换指定规则集的启用状态", func() { changeRule("toggle") }),
					action("上移指定规则集", func() { changeRule("up") }),
					action("移除指定规则集", func() { changeRule("remove") }),
					action("预览已下载的规则集", func() {
						name := ruleName.Get()
						run(func(context.Context) (string, error) {
							set, err := findRuleSet(name)
							if err != nil {
								return "", err
							}
							return set.preview()
						}, func(preview string) {
							rulePreview.Set(preview)
							status.Set("规则集预览已更新")
						})
					}),
					core.Text{ContentFunc: rulePreview.Get, Style: core.Style{}},
					input("规则集的目标策略", rulePolicy),
					action("用规则集生成配置副本", func() {
						name, policy := ruleName.Get(), rulePolicy.Get()
						changeLibrary(func(_ context.Context, library *profileLibrary) error {
							set, err := findRuleSet(name)
							if err != nil {
								return err
							}
							return library.addRuleSetCopy(set, policy)
						}, "已生成并选中配置副本")
					}),
					core.Text{ContentFunc: ruleList.Get, Style: core.Style{}},
					core.Text{Content: "插件", TestID: "section:plugins"},
					input("插件 JavaScript 路径或 URL", pluginPath),
					input("插件中心 HTTPS 索引地址", pluginCatalogSource),
					action("更新指定插件源", func() {
						source := strings.TrimSpace(pluginCatalogSource.Get())
						run(func(ctx context.Context) (string, error) {
							return refreshPluginCatalog(ctx, source)
						}, pluginCatalogOutput.Set)
					}),
					input("在所选插件源搜索名称、标签或 ID", pluginCatalogQuery),
					action("搜索已缓存的插件索引", func() {
						source, query := strings.TrimSpace(pluginCatalogSource.Get()), pluginCatalogQuery.Get()
						run(func(context.Context) (string, error) {
							return searchPluginCatalog(source, query)
						}, pluginCatalogOutput.Set)
					}),
					core.Text{ContentFunc: pluginCatalogOutput.Get, Style: core.Style{}},
					input("要安装的插件中心条目 ID", pluginCatalogID),
					action("从所选插件源安装 JavaScript 插件", func() {
						source, id := strings.TrimSpace(pluginCatalogSource.Get()), pluginCatalogID.Get()
						changePlugins(func(ctx context.Context, store *pluginLibrary) error {
							return store.installCatalogPlugin(ctx, source, id)
						})
					}),
					input("可选插件名称", pluginName),
					action("安装 JavaScript 插件", func() {
						path, name := pluginPath.Get(), pluginName.Get()
						changePlugins(func(ctx context.Context, store *pluginLibrary) error { return store.install(ctx, path, name) })
					}),
					action("刷新插件列表", func() { changePlugins(nil) }),
					core.Text{ContentFunc: pluginList.Get, Style: core.Style{}},
					input("插件编号", pluginNumber),
					input("自动触发器（onGenerate / onSubscribe，以空格分隔）", pluginHooks),
					action("保存指定插件的自动触发器", func() {
						number, hooks := pluginNumber.Get(), pluginHooks.Get()
						changePlugins(func(_ context.Context, store *pluginLibrary) error {
							return store.configureHooks(number, hooks)
						})
					}),
					action("切换插件启用状态", func() {
						number := pluginNumber.Get()
						changePlugins(func(ctx context.Context, store *pluginLibrary) error { return store.changeContext(ctx, number, false) })
					}),
					action("卸载插件", func() {
						number := pluginNumber.Get()
						changePlugins(func(ctx context.Context, store *pluginLibrary) error { return store.changeContext(ctx, number, true) })
					}),
					action("按编号更新插件", func() {
						number := pluginNumber.Get()
						changePlugins(func(ctx context.Context, store *pluginLibrary) error {
							return store.refresh(ctx, number)
						})
					}),
					action("更新全部已登记来源的插件", func() {
						run(func(ctx context.Context) (string, error) {
							store, err := openPluginLibrary()
							if err != nil {
								return "", err
							}
							return store.refreshAll(ctx)
						}, status.Set)
					}),
					action("为指定插件添加 onTask 计划", func() {
						number, expression := pluginNumber.Get(), taskCron.Get()
						changeTasks(func(tasks []scheduledTask) ([]scheduledTask, error) {
							return appendPluginTask(tasks, number, expression)
						})
					}),
					action("手动触发插件 onRun", func() {
						number := pluginNumber.Get()
						run(func(ctx context.Context) (string, error) {
							store, err := openPluginLibrary()
							if err != nil {
								return "", err
							}
							return store.run(ctx, number)
						}, status.Set)
					}),
					action("Sub-Store", func() {
						cx.OpenURL("https://sub.xream.eu.org/", func(opened bool) {
							if !opened {
								status.Set("无法打开 Sub-Store")
							}
						})
					}),
				},
			}
			if runtime.GOOS == "windows" {
				page.Children = append(page.Children,
					core.Text{Content: "Windows 设置与日志", TestID: "section:windows"},
					action("用选中的配置重启 Windows 核心", restartWindowsCore),
					input("运行时 Windows TUN 网卡名称", tunDevice),
					input("运行时 Windows TUN 堆栈（system / gvisor / mixed）", tunStack),
					action("应用运行时 Windows TUN 设置", func() {
						device, stack := tunDevice.Get(), tunStack.Get()
						control(func(ctx context.Context, api controller) (string, error) {
							return "已提交 Windows TUN 设置", api.patchNetwork(ctx, "", device, stack)
						}, status.Set)
					}),
					action("以 Windows TUN 模式启动", func() { startSelectedCore(true) }),
					action("用 Mihomo 校验选中的配置", func() {
						path := profile.Get()
						run(func(ctx context.Context) (string, error) {
							return "Mihomo 配置校验通过", kernel.validateProfile(ctx, path)
						}, status.Set)
					}),
					base.Checkbox{
						Label:   "启动核心时启用 Windows 系统代理",
						Checked: autoSystemProxy.Get, OnChange: autoSystemProxy.Set,
					},
					base.Checkbox{
						Label:   "打开 Stillwind 时启动选中的核心配置",
						Checked: autoStartCore.Get, OnChange: autoStartCore.Set,
					},
					base.Checkbox{
						Label:   "自动启动时启用 Windows TUN",
						Checked: autoStartTUN.Get, OnChange: autoStartTUN.Set,
					},
					base.Checkbox{
						Label:   "选中配置变更或规则集更新后重启运行中的 Windows 核心",
						Checked: restartOnProfileChange.Get, OnChange: restartOnProfileChange.Set,
					},
					base.Checkbox{
						Label:   "退出后保留 Windows 核心（恢复系统代理，需自行结束进程）",
						Checked: keepCore.Get, OnChange: keepCore.Set,
					},
					action("保存 Windows 连接启动设置", func() {
						settings := connectionSettings{
							KeepCore: keepCore.Get(), StartCore: autoStartCore.Get(), RestartOnProfileChange: restartOnProfileChange.Get(), ForceTUN: autoStartTUN.Get(),
							SystemProxy: autoSystemProxy.Get(), ProxyKind: systemProxyKind.Get(),
							ProxyBypass: systemProxyBypass.Get(),
						}
						run(func(context.Context) (string, error) {
							path, err := connectionSettingsPath()
							if err != nil {
								return "", err
							}
							return "Windows 连接启动设置已保存", writeJSON(path, settings)
						}, status.Set)
					}),
					input("系统代理端口（http / socks / mixed，留空自动）", systemProxyKind),
					input("系统代理绕过地址（分号分隔，留空沿用系统设置）", systemProxyBypass),
					action("启用 Windows 系统代理", func() {
						kind, bypass := systemProxyKind.Get(), systemProxyBypass.Get()
						run(func(ctx context.Context) (string, error) {
							return "系统代理已启用", kernel.enableSystemProxy(ctx, kind, bypass)
						}, status.Set)
					}),
					action("恢复 Windows 系统代理", func() {
						run(func(context.Context) (string, error) {
							return "已释放 Stillwind 系统代理", kernel.disableSystemProxy()
						}, status.Set)
					}),
					input("核心日志关键字（留空显示全部）", logKeyword),
					input("日志级别（debug / info / warning / error，留空全部）", logLevel),
					base.Checkbox{Label: "实时刷新日志", Checked: liveLogs.Get, OnChange: liveLogs.Set},
					action("刷新核心日志", refreshLogs),
					action("复制显示的日志", func() {
						if text := logs.Get(); text != "" {
							cx.SetClipboard(text)
						}
					}),
					action("清空核心日志", func() {
						kernel.clearLogs()
						logs.Set("")
					}),
					core.Text{ContentFunc: logs.Get, Style: core.Style{FontSize: 13}},
				)
			}
			if runtime.GOOS == "android" {
				packages := core.NewSignal(cx, "")
				savePackages := func(mode string) {
					names := strings.Fields(strings.ReplaceAll(packages.Get(), ",", " "))
					if mode == "" {
						names = nil
					}
					changeLibrary(func(_ context.Context, library *profileLibrary) error {
						doc, err := openProfileDocument(library.current())
						if err != nil {
							return err
						}
						data, err := androidPackageProfile(doc, mode, names)
						if err != nil {
							return err
						}
						return library.addGeneratedCopy(data, "Android VPN")
					}, "已选中应用名单配置副本，重新连接后生效")
				}
				page.Children = append(page.Children,
					input("应用包名，用空格或英文逗号分隔", packages),
					core.Text{Content: "Android VPN", TestID: "section:android-vpn"},
					action("生成仅允许这些应用的配置副本", func() { savePackages("include-package") }),
					action("生成排除这些应用的配置副本", func() { savePackages("exclude-package") }),
					action("生成清除应用名单的配置副本", func() { savePackages("") }),
					action("用选中的配置重启 Android VPN", func() {
						path := profile.Get()
						run(func(ctx context.Context) (string, error) {
							return "", kernel.validateProfile(ctx, path)
						}, func(string) {
							cx.CallHost("stillwind.vpn.restart", nil, func(_ any, err error) {
								if err != nil {
									status.Set(err.Error())
									return
								}
								status.Set("正在重启 Android VPN…")
							})
						})
					}),
				)
				page.Children = append(page.Children, action("打开系统 VPN 设置（始终开启）", func() {
					cx.CallHost("stillwind.vpn.settings", nil, func(_ any, err error) {
						if err != nil {
							status.Set(err.Error())
						}
					})
				}), action("切换 Android 开机自动连接", func() {
					cx.CallHost("stillwind.vpn.boot", nil, func(value any, err error) {
						if err != nil {
							status.Set(err.Error())
						} else if enabled, _ := value.(bool); enabled {
							status.Set("已开启开机自动连接，请确保已授予 VPN 权限")
						} else {
							status.Set("已关闭开机自动连接")
						}
					})
				}))
				page.Children = append(page.Children, action("检查 Android VPN 配置", func() {
					path := profile.Get()
					run(func(ctx context.Context) (string, error) {
						return "Android VPN 配置预检查通过", kernel.validateProfile(ctx, path)
					}, status.Set)
				}))
				page.Children = append(page.Children, action("请求 Android VPN 授权", func() {
					cx.CallHost("stillwind.vpn.prepare", nil, func(result any, err error) {
						if err != nil {
							status.Set("VPN 授权请求失败：" + err.Error())
							return
						}
						if granted, _ := result.(bool); !granted {
							status.Set("系统未授予 VPN 权限")
							return
						}
						status.Set("已取得 VPN 授权")
					})
				}))
			}
			reloadData := func() {
				var library profileLibrary
				var plugins, tasks, rules string
				run(func(context.Context) (string, error) {
					libraryMu.Lock()
					var err error
					library, err = readLibrary()
					libraryMu.Unlock()
					if err != nil {
						return "", err
					}
					store, err := openPluginLibrary()
					if err != nil {
						return "", err
					}
					plugins = store.summary()
					tasks, err = scheduler.change(nil)
					if err != nil {
						return "", err
					}
					rules, err = updateRuleSets(nil)
					return "数据列表已重新加载", err
				}, func(message string) {
					showProfileLibrary(library, message, false)
					pluginList.Set(plugins)
					taskList.Set(tasks)
					ruleList.Set(rules)
					nativeMenus.refresh()
				})
			}
			pageActions := nativePageActions{App: app, View: cx, Kernel: &kernel, Scheduler: &scheduler, Desktop: desktopUI, DNS: &dnsLease, Status: status, PluginNumber: pluginNumber, CatalogSource: pluginCatalogSource, CatalogID: pluginCatalogID, Profile: profile.Get, ReloadData: reloadData, Running: func() bool { return runningProfile.Get() != "" }, Cancel: func() {
				if cancelOperation != nil {
					cancelOperation()
				}
			}, Run: run, ChangeLibrary: changeLibrary, ChangePlugins: changePlugins}
			appendNativePages(&page, pageActions)
			appendScopedAutomation(&page, pageActions)
			appendAndroidFiles(&page, pageActions)
			appendAndroidAppSelector(&page, cx, status, func() bool { return runningProfile.Get() != "" }, func() {
				cx.CallHost("stillwind.vpn.restart", nil, func(_ any, err error) {
					if err != nil {
						status.Set(err.Error())
					} else {
						status.Set("正在应用新名单并重启 VPN")
					}
				})
			})
			if nativeErr != nil {
				status.Set("无法读取原生设置：" + nativeErr.Error())
			}
			return core.View{
				StyleFunc: func() core.Style { return core.Style{FlexGrow: 1, Background: cx.Palette().Background} },
				Children: []core.Node{core.Stack{Style: core.Style{FlexGrow: 1}, Children: []core.Node{
					buildWorkspaceNavigation(cx, page, nativeMenus),
					pluginUI,
					core.Text{
						ContentFunc: status.Get, Role: core.RoleStatus, MaxLines: 3,
						Style: core.Style{Padding: core.All(12), FontSize: 14},
					},
				}}},
			}
		})
	}, append([]nsgo.Option{nsgo.WindowSize(540, 640)}, desktopOptions()...)...)
	_ = desktopAfterRun()
}
