package main

import (
	"context"
	"encoding/json"
	"github.com/nsgo-dev/nsgo/core"
	"runtime"
	"strconv"
)

type nativePageActions struct {
	App, View                              *core.Scope
	Kernel                                 *coreProcess
	Scheduler                              *taskScheduler
	Desktop                                *desktopSession
	DNS                                    *systemDNSLease
	Status                                 *core.Signal[string]
	PluginNumber, CatalogSource, CatalogID *core.Signal[string]
	Running                                func() bool
	Cancel                                 func()
	Run                                    func(func(context.Context) (string, error), func(string))
	ChangeLibrary                          func(func(context.Context, *profileLibrary) error, string)
	ChangePlugins                          func(func(context.Context, *pluginLibrary) error)
}

func appendNativePages(page *core.Stack, actions nativePageActions) {
	cx, app := actions.View, actions.App
	run, status := actions.Run, actions.Status
	input := func(label string, value *core.Signal[string]) core.Node {
		return core.Input{Placeholder: tr(label), Value: value.Get, OnChange: value.Set, Style: core.Style{Padding: core.All(8)}}
	}
	button := func(label string, action func()) core.Node {
		return core.Text{Content: tr(label), Role: core.RoleButton, Style: core.Style{Padding: core.All(8)}, OnPress: func(core.PressEvent) { action() }}
	}
	pluginSettings := core.NewSignal(cx, "{}")
	legacyPath := core.NewSignal(cx, "")
	legacyOutput := core.NewSignal(cx, "")
	backupPath := core.NewSignal(cx, "")
	restoredPath := core.NewSignal(cx, "")
	nativeSettingsInput := core.NewSignal(cx, nativeSettingsJSON())
	localePath := core.NewSignal(cx, "")
	localeCode := core.NewSignal(cx, "")
	updateOutput := core.NewSignal(cx, "Stillwind "+appVersion+" · "+appRevision)
	var legacyPlan legacyMigrationPlan
	var previewedPath string
	page.Children = append(page.Children,
		input("插件设置 JSON", pluginSettings),
		button("读取指定插件设置", func() {
			number := actions.PluginNumber.Get()
			run(func(context.Context) (string, error) {
				store, err := openPluginLibrary()
				if err != nil {
					return "", err
				}
				return store.settingsSummary(number)
			}, pluginSettings.Set)
		}),
		button("保存指定插件设置", func() {
			number, raw := actions.PluginNumber.Get(), pluginSettings.Get()
			actions.ChangePlugins(func(ctx context.Context, store *pluginLibrary) error {
				return store.configureSettings(ctx, number, raw)
			})
		}),
		button("重置指定插件设置", func() {
			number := actions.PluginNumber.Get()
			actions.ChangePlugins(func(ctx context.Context, store *pluginLibrary) error {
				return store.configureSettings(ctx, number, "{}")
			})
		}),
		button("上移指定插件", func() {
			number := actions.PluginNumber.Get()
			actions.ChangePlugins(func(ctx context.Context, store *pluginLibrary) error { return store.move(number, -1) })
		}),
		button("下移指定插件", func() {
			number := actions.PluginNumber.Get()
			actions.ChangePlugins(func(ctx context.Context, store *pluginLibrary) error { return store.move(number, 1) })
		}),
		button("升级所选插件中心条目", func() {
			source, id := actions.CatalogSource.Get(), actions.CatalogID.Get()
			actions.ChangePlugins(func(ctx context.Context, store *pluginLibrary) error {
				return store.updateCatalogPlugin(ctx, source, id)
			})
		}),
		button("从剪贴板转换分享链接", func() {
			cx.ReadClipboard(func(text string) {
				actions.ChangeLibrary(func(ctx context.Context, library *profileLibrary) error {
					data, err := convertShareLinks(text)
					if err != nil {
						return err
					}
					return library.addGeneratedCopy(data, "分享链接")
				}, "已创建分享链接配置")
			})
		}),
		input("旧版数据目录或最终 YAML 的绝对路径", legacyPath),
		button("预览旧数据迁移", func() {
			path := legacyPath.Get()
			var plan legacyMigrationPlan
			run(func(context.Context) (string, error) {
				var err error
				plan, err = previewLegacyMigration(path)
				if err != nil {
					return "", err
				}
				return plan.summary(), nil
			}, func(text string) { legacyPlan = plan; previewedPath = path; legacyOutput.Set(text) })
		}),
		core.Text{ContentFunc: legacyOutput.Get, Style: core.Style{FontSize: 13}},
		button("导入已预览的旧数据", func() {
			if previewedPath == "" || previewedPath != legacyPath.Get() {
				status.Set("请先预览当前迁移目录")
				return
			}
			if actions.Running() {
				status.Set("请先停止核心再导入旧数据")
				return
			}
			plan := legacyPlan
			actions.ChangeLibrary(func(ctx context.Context, library *profileLibrary) error {
				_, err := plan.importInto(library)
				if err != nil {
					return err
				}
				return actions.Scheduler.reload()
			}, "已导入旧数据，插件和任务保持停用")
		}),
		input("备份 ZIP 的绝对路径", backupPath),
		button("备份 Stillwind 数据", func() {
			path := backupPath.Get()
			run(func(context.Context) (string, error) { return createDataBackup(path) }, status.Set)
		}),
		button("恢复备份到独立目录", func() {
			path := backupPath.Get()
			run(func(context.Context) (string, error) { return restoreDataBackup(path) }, func(path string) { restoredPath.Set(path); status.Set("备份已恢复，可应用恢复的数据") })
		}),
		input("已恢复的数据目录", restoredPath),
		button("应用恢复的数据并退出", func() {
			if actions.Running() {
				status.Set("请先停止核心再应用恢复")
				return
			}
			path := restoredPath.Get()
			run(func(ctx context.Context) (string, error) {
				actions.Scheduler.close()
				defer func() { _ = actions.Scheduler.reload() }()
				if err := disposePluginRuntimes(ctx); err != nil {
					return "", err
				}
				return applyRestoredDataBackup(path)
			}, func(message string) { status.Set(message); app.Quit() })
		}),
		input("外观、语言和下载设置 JSON", nativeSettingsInput),
		button("保存原生应用设置", func() {
			settings, err := configureNativeSettings(nativeSettingsInput.Get())
			if err == nil {
				err = applyNativeAppearance(cx, settings)
			}
			if err != nil {
				status.Set(err.Error())
			} else {
				status.Set("设置已保存，语言切换后请重新打开应用")
			}
		}),
		input("语言包 JSON 的绝对路径", localePath),
		button("安装本地语言包", func() {
			path := localePath.Get()
			run(func(context.Context) (string, error) { return installNativeLocale(path) }, status.Set)
		}),
		input("要卸载的语言代码", localeCode),
		button("卸载语言包", func() {
			code := localeCode.Get()
			run(func(context.Context) (string, error) { return "语言包已卸载", removeNativeLocale(code) }, status.Set)
		}),
		button("查看已安装语言包", func() { run(func(context.Context) (string, error) { return nativeLocalesSummary() }, status.Set) }),
		button("打开应用数据目录", func() {
			if err := openNativeDataDir(cx, func(opened bool) {
				if !opened {
					status.Set("无法打开数据目录")
				}
			}); err != nil {
				status.Set(err.Error())
			}
		}),
		core.Text{ContentFunc: updateOutput.Get, Style: core.Style{FontSize: 13}},
		button("检查 Stillwind 正式版本", func() {
			run(func(ctx context.Context) (string, error) {
				release, err := getRelease(ctx, appRepository, "stable")
				if err != nil {
					return "", err
				}
				return release.summary(), nil
			}, updateOutput.Set)
		}),
		button("下载并校验应用更新", func() { run(stageAppUpdate, updateOutput.Set) }),
		button("安装已下载的应用更新", func() {
			if runtime.GOOS == "android" {
				run(func(context.Context) (string, error) {
					stage, _, err := readStagedAppUpdate()
					return stage.Package, err
				}, func(name string) {
					cx.CallHost("stillwind.update.install", name, func(_ any, err error) {
						if err != nil {
							status.Set(err.Error())
						} else {
							status.Set("已打开 Android 安装器")
						}
					})
				})
				return
			}
			run(func(ctx context.Context) (string, error) {
				if err := actions.Kernel.stop(); err != nil {
					return "", err
				}
				return "即将安装更新", scheduleAppInstall()
			}, func(string) { app.Quit() })
		}),
		button("取消当前后台操作", actions.Cancel),
		button("打开 GitHub 构建与下载", func() {
			cx.OpenURL("https://github.com/ked33/Stillwind/actions/workflows/build.yml", func(opened bool) {
				if !opened {
					status.Set("无法打开构建页面")
				}
			})
		}),
		button("打开 Stillwind 发布页", func() { cx.OpenURL("https://github.com/ked33/Stillwind/releases", func(bool) {}) }),
	)
	if runtime.GOOS == "windows" {
		desktopInput := core.NewSignal(cx, actions.Desktop.settingsJSON())
		coreSettingsInput := core.NewSignal(cx, `{"Channel":"stable","CPU":"compatible","Args":[],"Env":{}}`)
		httpEndpoint := core.NewSignal(cx, "127.0.0.1:7890")
		socksEndpoint := core.NewSignal(cx, "")
		uwpSID := core.NewSignal(cx, "")
		dnsIndex := core.NewSignal(cx, "")
		dnsServers := core.NewSignal(cx, "")
		page.Children = append(page.Children,
			input("终端 HTTP 代理地址", httpEndpoint), input("终端 SOCKS 代理地址", socksEndpoint),
			button("复制终端代理命令", func() {
				text, err := terminalProxyCommands(httpEndpoint.Get(), socksEndpoint.Get())
				if err != nil {
					status.Set(err.Error())
				} else {
					cx.SetClipboard(text)
					status.Set("终端代理命令已复制")
				}
			}),
			button("列举 UWP 回环豁免和包 SID", func() { run(listUWPLoopback, status.Set) }),
			input("UWP 包 SID", uwpSID),
			button("启用指定 UWP 回环豁免", func() {
				sid := uwpSID.Get()
				run(func(ctx context.Context) (string, error) {
					return "UWP 回环豁免已启用", changeUWPLoopback(ctx, sid, true)
				}, status.Set)
			}),
			button("删除指定 UWP 回环豁免", func() {
				sid := uwpSID.Get()
				run(func(ctx context.Context) (string, error) {
					return "UWP 回环豁免已删除", changeUWPLoopback(ctx, sid, false)
				}, status.Set)
			}),
			input("系统网卡 InterfaceIndex", dnsIndex), input("运行期间的系统 DNS 地址", dnsServers),
			button("设置系统 DNS 并在停止时恢复", func() {
				if !actions.Running() {
					status.Set("请先启动核心再设置系统 DNS")
					return
				}
				index, err := strconv.Atoi(dnsIndex.Get())
				if err != nil {
					status.Set("请输入网卡 InterfaceIndex")
					return
				}
				servers := dnsServers.Get()
				run(func(ctx context.Context) (string, error) {
					return "系统 DNS 已设置", actions.DNS.apply(ctx, index, servers)
				}, status.Set)
			}),
			button("恢复原系统 DNS", func() {
				run(func(ctx context.Context) (string, error) { return "已恢复系统 DNS", actions.DNS.restore(ctx) }, status.Set)
			}),
			button("清理核心下载缓存", func() { run(func(context.Context) (string, error) { return clearCoreDownloadCache() }, status.Set) }),
			button("打开核心目录", func() {
				address, err := coreDirectoryURL()
				if err != nil {
					status.Set(err.Error())
				} else {
					cx.OpenURL(address, func(bool) {})
				}
			}),
			input("桌面行为与快捷键 JSON", desktopInput),
			button("保存桌面行为与快捷键", func() {
				if err := actions.Desktop.configure(desktopInput.Get()); err != nil {
					status.Set(err.Error())
				} else {
					status.Set("桌面设置已保存")
				}
			}),
			button("查询开机启动状态", func() {
				actions.Desktop.launchAtLogin(func(enabled bool) {
					if enabled {
						status.Set("已启用开机启动")
					} else {
						status.Set("未启用开机启动")
					}
				})
			}),
			button("切换开机启动", func() {
				actions.Desktop.launchAtLogin(func(enabled bool) {
					actions.Desktop.setLaunchAtLogin(!enabled, func(on bool) {
						if on {
							status.Set("已启用开机启动")
						} else {
							status.Set("已关闭开机启动")
						}
					})
				})
			}),
			button("以管理员身份重新启动", func() {
				if err := actions.Desktop.requestAdministrator(); err != nil {
					status.Set(err.Error())
				}
			}),
			input("核心通道、CPU 等级与运行参数 JSON", coreSettingsInput),
			button("读取核心运行参数", func() {
				run(func(context.Context) (string, error) {
					settings, err := readCoreLaunchSettings()
					if err != nil {
						return "", err
					}
					data, err := json.Marshal(settings)
					return string(data), err
				}, coreSettingsInput.Set)
			}),
			button("保存核心运行参数", func() {
				text := coreSettingsInput.Get()
				run(func(context.Context) (string, error) {
					settings, err := parseCoreLaunchSettings(text)
					if err != nil {
						return "", err
					}
					path, err := coreSettingsPath()
					if err != nil {
						return "", err
					}
					return "核心参数已保存，下次启动生效", writeJSON(path, settings)
				}, status.Set)
			}),
			button("查看本地核心版本", func() {
				run(func(ctx context.Context) (string, error) {
					binary, err := mihomoBinary()
					if err != nil {
						return "", err
					}
					return localCoreVersion(ctx, binary)
				}, updateOutput.Set)
			}),
			button("检查所选核心通道", func() {
				text := coreSettingsInput.Get()
				run(func(ctx context.Context) (string, error) {
					settings, err := parseCoreLaunchSettings(text)
					if err != nil {
						return "", err
					}
					release, err := getRelease(ctx, coreRepository, settings.Channel)
					if err != nil {
						return "", err
					}
					return release.summary(), nil
				}, updateOutput.Set)
			}),
			button("下载并安装核心更新", func() {
				text := coreSettingsInput.Get()
				run(func(ctx context.Context) (string, error) {
					settings, err := parseCoreLaunchSettings(text)
					if err != nil {
						return "", err
					}
					return actions.Kernel.updateCore(ctx, settings.Channel, settings.CPU)
				}, updateOutput.Set)
			}),
			button("回滚上一个核心版本", func() {
				run(func(context.Context) (string, error) { return "核心版本已回滚", actions.Kernel.rollbackCore() }, status.Set)
			}),
			button("打开核心发布页", func() { cx.OpenURL("https://github.com/MetaCubeX/mihomo/releases", func(bool) {}) }),
		)
	}
}
