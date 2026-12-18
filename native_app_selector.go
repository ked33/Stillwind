package main

import (
	"encoding/json"
	"fmt"
	"runtime"
	"sort"
	"strings"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

func appendAndroidAppSelector(page *core.Stack, cx *core.Scope, status *core.Signal[string], running func() bool, restart func()) {
	if runtime.GOOS != "android" {
		return
	}
	apps := core.NewSignalFunc(cx, []nativeAndroidApp{}, nil)
	selected := core.NewSignalFunc(cx, map[string]bool{}, nil)
	query := core.NewSignal(cx, "")
	order := core.NewSignal(cx, "selected")
	showSystem := core.NewSignal(cx, false)
	onlySelected := core.NewSignal(cx, false)
	limit := core.NewSignal(cx, 100)
	mode := core.NewSignal(cx, "all")
	override := core.NewSignal(cx, false)
	bypassPrivate := core.NewSignal(cx, false)
	allowBypass := core.NewSignal(cx, false)
	systemProxy := core.NewSignal(cx, false)
	autoRestart := core.NewSignal(cx, false)
	dynamicNotification := core.NewSignal(cx, true)
	reduceScreenOff := core.NewSignal(cx, true)
	dnsHijacking := core.NewSignal(cx, true)
	ipv6 := core.NewSignal(cx, "inherit")
	loading := core.NewSignal(cx, false)
	button := func(label string, fn func()) core.Node {
		return core.Text{Content: tr(label), Role: core.RoleButton, Style: core.Style{Padding: core.All(8)}, OnPress: func(core.PressEvent) { fn() }}
	}
	load := func() {
		if loading.Get() {
			return
		}
		loading.Set(true)
		cx.CallHost("stillwind.apps.list", nil, func(value any, err error) {
			loading.Set(false)
			if err != nil {
				status.Set(err.Error())
				return
			}
			text, _ := value.(string)
			var rows []nativeAndroidApp
			if len(text) > 8<<20 || json.Unmarshal([]byte(text), &rows) != nil {
				status.Set("系统应用列表格式无效")
				return
			}
			apps.Set(rows)
			status.Set(fmt.Sprintf("已读取 %d 个已安装应用", len(rows)))
		})
		cx.CallHost("stillwind.apps.get", nil, func(value any, err error) {
			if err != nil {
				status.Set(err.Error())
				return
			}
			text, _ := value.(string)
			settings := nativeAndroidVPNSettings{Mode: "all", DynamicNotification: true, ReduceWhenScreenOff: true, DNSHijacking: true}
			if json.Unmarshal([]byte(text), &settings) != nil {
				status.Set("VPN 应用设置格式无效")
				return
			}
			values := make(map[string]bool)
			for _, name := range settings.Packages {
				values[name] = true
			}
			selected.Set(values)
			mode.Set(settings.Mode)
			override.Set(settings.Override)
			bypassPrivate.Set(settings.BypassPrivate)
			allowBypass.Set(settings.AllowBypass)
			systemProxy.Set(settings.SystemProxy)
			autoRestart.Set(settings.AutoRestart)
			dynamicNotification.Set(settings.DynamicNotification)
			reduceScreenOff.Set(settings.ReduceWhenScreenOff)
			dnsHijacking.Set(settings.DNSHijacking)
			ipv6.Set("inherit")
			if settings.IPv6 != nil {
				if *settings.IPv6 {
					ipv6.Set("true")
				} else {
					ipv6.Set("false")
				}
			}
		})
	}
	visible := func() []nativeAndroidApp {
		return nativeAndroidAppRows(apps.Get(), selected.Get(), query.Get(), order.Get(), showSystem.Get(), onlySelected.Get())
	}
	mutate := func(action string) {
		next := make(map[string]bool)
		for key, value := range selected.Get() {
			next[key] = value
		}
		for _, app := range visible() {
			switch action {
			case "all":
				next[app.PackageName] = true
			case "none":
				delete(next, app.PackageName)
			case "invert":
				if next[app.PackageName] {
					delete(next, app.PackageName)
				} else {
					next[app.PackageName] = true
				}
			}
		}
		selected.Set(next)
	}
	save := func(reconnect bool) {
		settings := nativeAndroidVPNSettings{Override: override.Get(), Mode: mode.Get(), BypassPrivate: bypassPrivate.Get(), AllowBypass: allowBypass.Get(), SystemProxy: systemProxy.Get(), AutoRestart: autoRestart.Get(), DynamicNotification: dynamicNotification.Get(), ReduceWhenScreenOff: reduceScreenOff.Get(), DNSHijacking: dnsHijacking.Get()}
		for name, on := range selected.Get() {
			if on {
				settings.Packages = append(settings.Packages, name)
			}
		}
		sort.Strings(settings.Packages)
		if ipv6.Get() != "inherit" {
			value := ipv6.Get() == "true"
			settings.IPv6 = &value
		}
		data, err := json.Marshal(settings)
		if err != nil {
			status.Set(err.Error())
			return
		}
		cx.CallHost("stillwind.apps.save", string(data), func(_ any, err error) {
			if err != nil {
				status.Set(err.Error())
				return
			}
			status.Set("VPN 应用设置已保存，重新连接后生效")
			if reconnect && running() != false && restart != nil {
				restart()
			}
		})
	}
	page.Children = append(page.Children, core.Text{Content: "Android 应用与 VPN 选项", TestID: "section:android-apps", Style: core.Style{FontSize: 22}}, button("读取已安装应用与 VPN 设置", load), base.Checkbox{Label: "使用应用级 VPN 设置覆盖配置 YAML", Checked: override.Get, OnChange: override.Set})
	for _, option := range []struct{ value, label string }{{"all", "所有应用使用 VPN"}, {"allow", "仅允许选中应用使用 VPN（白名单）"}, {"deny", "选中应用绕过 VPN（黑名单）"}} {
		choice := option
		page.Children = append(page.Children, core.Text{ContentFunc: func() string {
			prefix := "○ "
			if mode.Get() == choice.value {
				prefix = "● "
			}
			return prefix + choice.label
		}, Role: core.RoleButton, OnPress: func(core.PressEvent) { mode.Set(choice.value) }})
	}
	page.Children = append(page.Children, core.Input{Placeholder: "搜索应用名称或包名", Value: query.Get, OnChange: func(value string) { query.Set(value); limit.Set(100) }, Style: core.Style{Padding: core.All(8)}}, base.Checkbox{Label: "显示系统应用", Checked: showSystem.Get, OnChange: showSystem.Set}, base.Checkbox{Label: "只显示已选应用", Checked: onlySelected.Get, OnChange: onlySelected.Set}, button("全选当前筛选结果", func() { mutate("all") }), button("取消当前筛选结果", func() { mutate("none") }), button("反选当前筛选结果", func() { mutate("invert") }), button("复制所选包名", func() {
		var names []string
		for name, on := range selected.Get() {
			if on {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		cx.SetClipboard(strings.Join(names, "\n"))
	}), button("从剪贴板合并包名", func() {
		cx.ReadClipboard(func(text string) {
			names, err := nativeAndroidPackages(text)
			if err != nil {
				status.Set(err.Error())
				return
			}
			next := make(map[string]bool)
			for key, value := range selected.Get() {
				next[key] = value
			}
			for _, name := range names {
				next[name] = true
			}
			selected.Set(next)
		})
	}))
	for _, option := range []struct{ value, label string }{{"selected", "已选优先"}, {"name", "按应用名称"}, {"package", "按包名"}, {"uid", "按 UID"}, {"installed", "按安装时间"}, {"updated", "按更新时间"}} {
		choice := option
		page.Children = append(page.Children, button(choice.label, func() { order.Set(choice.value) }))
	}
	page.Children = append(page.Children, core.Dynamic(func(scope *core.Scope) core.Node {
		rows := visible()
		nodes := []core.Node{core.Text{Content: fmt.Sprintf("符合筛选 %d 项，已选 %d 项", len(rows), len(selected.Get()))}}
		for _, app := range rows[:min(len(rows), limit.Get())] {
			app := app
			label := app.Label + " · " + app.PackageName
			if app.System {
				label += " · 系统"
			}
			if app.Missing {
				label += " · 未安装（保留名单）"
			}
			nodes = append(nodes, base.Checkbox{Label: label, Checked: func() bool { return selected.Get()[app.PackageName] }, OnChange: func(on bool) {
				next := make(map[string]bool)
				for key, value := range selected.Get() {
					next[key] = value
				}
				if on {
					next[app.PackageName] = true
				} else {
					delete(next, app.PackageName)
				}
				selected.Set(next)
			}})
		}
		if len(rows) > limit.Get() {
			nodes = append(nodes, button("显示更多应用", func() { limit.Set(limit.Get() + 100) }))
		}
		return core.Stack{Children: nodes}
	}))
	for _, option := range []struct {
		label  string
		signal *core.Signal[bool]
	}{{"绕过私有网络", bypassPrivate}, {"允许应用自行绕过 VPN", allowBypass}, {"配置 VPN HTTP 系统代理", systemProxy}, {"VPN 核心退出后自动重连", autoRestart}, {"通知显示实时流量", dynamicNotification}, {"屏幕关闭时减少流量刷新", reduceScreenOff}, {"启用 DNS 劫持", dnsHijacking}} {
		item := option
		page.Children = append(page.Children, base.Checkbox{Label: item.label, Checked: item.signal.Get, OnChange: item.signal.Set})
	}
	for _, option := range []struct{ value, label string }{{"inherit", "IPv6 遵循配置"}, {"true", "启用 IPv6"}, {"false", "关闭 IPv6"}} {
		choice := option
		page.Children = append(page.Children, core.Text{ContentFunc: func() string {
			prefix := "○ "
			if ipv6.Get() == choice.value {
				prefix = "● "
			}
			return prefix + choice.label
		}, Role: core.RoleButton, OnPress: func(core.PressEvent) { ipv6.Set(choice.value) }})
	}
	page.Children = append(page.Children, button("保存应用与 VPN 设置", func() { save(false) }), button("保存并重新连接当前 VPN", func() { save(true) }))
}
