package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

type nativePluginMenuEntry struct{ File, Name, Scope, Label string }
type nativePluginMenuController struct {
	cx          *core.Scope
	status      *core.Signal[string]
	run         func(func(context.Context) (string, error), func(string))
	arguments   func(string) []any
	entries     *core.Signal[[]nativePluginMenuEntry]
	pending     bool
	closed      bool
	transformed []core.MenuItem
	fingerprint string
	applyTray   func(map[string]any)
	direct      []core.MenuItem
}

func installNativePluginMenus(app, cx *core.Scope, status *core.Signal[string], run func(func(context.Context) (string, error), func(string)), arguments func(string) []any, applyTray func(map[string]any)) *nativePluginMenuController {
	controller := &nativePluginMenuController{cx: cx, status: status, run: run, arguments: arguments, applyTray: applyTray, entries: core.NewSignalFunc(cx, []nativePluginMenuEntry{}, nil)}
	app.Run(func() { app.OnQuit(func(context.Context) { controller.closed = true }) })
	controller.refresh()
	return controller
}

func (controller *nativePluginMenuController) refresh() {
	go func() {
		store, err := openPluginLibrary()
		entries := []nativePluginMenuEntry{}
		if err == nil {
			for _, plugin := range store.plugins {
				if plugin.Disabled {
					continue
				}
				for label := range plugin.Menus {
					entries = append(entries, nativePluginMenuEntry{plugin.File, plugin.Name, "", label})
				}
				for scope, menus := range plugin.Context {
					for label := range menus {
						entries = append(entries, nativePluginMenuEntry{plugin.File, plugin.Name, scope, label})
					}
				}
			}
			sort.Slice(entries, func(i, j int) bool {
				return entries[i].Name+entries[i].Scope+entries[i].Label < entries[j].Name+entries[j].Scope+entries[j].Label
			})
		}
		controller.cx.Post(func() {
			if controller.closed {
				return
			}
			if err != nil {
				controller.status.Set(err.Error())
				return
			}
			controller.entries.Set(entries)
			controller.fingerprint = ""
		})
	}()
}

func (controller *nativePluginMenuController) execute(entry nativePluginMenuEntry) {
	var args []any
	if controller.arguments != nil {
		args = controller.arguments(entry.Scope)
	}
	controller.run(func(ctx context.Context) (string, error) {
		store, err := openPluginLibrary()
		if err != nil {
			return "", err
		}
		for i, plugin := range store.plugins {
			if plugin.File != entry.File {
				continue
			}
			number := strconv.Itoa(i + 1)
			if entry.Scope == "" {
				return store.runMenu(ctx, number, entry.Label, args)
			}
			return store.runContextMenu(ctx, number, entry.Scope, entry.Label, args)
		}
		return "", fmt.Errorf("插件菜单来源已卸载：%s", entry.Name)
	}, controller.status.Set)
}

func (controller *nativePluginMenuController) context(scope string) []core.MenuItem {
	items := []core.MenuItem{}
	for _, entry := range controller.entries.Get() {
		if entry.Scope != scope {
			continue
		}
		entry := entry
		items = append(items, core.MenuItem{Label: entry.Name + " · " + entry.Label, OnSelect: func() { controller.execute(entry) }})
	}
	return items
}

func (controller *nativePluginMenuController) workspaceNode() core.Node {
	return core.Dynamic(func(cx *core.Scope) core.Node {
		nodes := []core.Node{core.Text{Content: "插件主菜单与上下文菜单", TestID: "section:plugin-menus", Style: core.Style{FontSize: 20}}, core.Text{Content: "刷新自定义插件菜单", Role: core.RoleButton, OnPress: func(core.PressEvent) { controller.refresh() }}}
		for _, entry := range controller.entries.Get() {
			entry := entry
			label := entry.Name + " · " + entry.Label
			if entry.Scope != "" {
				label = "[" + entry.Scope + "] " + label
			}
			nodes = append(nodes, core.Text{Content: label, Role: core.RoleButton, Style: core.Style{Padding: core.All(8)}, OnPress: func(core.PressEvent) { controller.execute(entry) }})
		}
		return core.Stack{Children: nodes}
	})
}

func (controller *nativePluginMenuController) contextRegion(scope string, node core.Node) core.Node {
	return core.View{Children: []core.Node{node}, OnContextMenu: func(event core.ContextMenuEvent) {
		items := controller.context(scope)
		if len(items) > 0 {
			desktop.PopupMenu(controller.cx, items, event.PagePosition, nil)
		}
	}}
}

func nativeMenuWire(items []core.MenuItem, prefix string, handlers map[string]func()) []map[string]any {
	result := []map[string]any{}
	for i, item := range items {
		id := fmt.Sprintf("native:%s%d", prefix, i)
		row := map[string]any{"type": "item", "text": item.Label, "event": id, "checked": item.Checked, "checkable": item.Checkable, "disabled": item.Disabled}
		if item.Separator {
			row["type"] = "separator"
		}
		if item.OnSelect != nil {
			handlers[id] = item.OnSelect
		}
		if len(item.Items) > 0 {
			row["children"] = nativeMenuWire(item.Items, prefix+strconv.Itoa(i)+".", handlers)
		}
		result = append(result, row)
	}
	return result
}

// Hooks run off the UI goroutine. The first opening uses the current base menu;
// the completed hook result is cached and the next opening uses it.
func (controller *nativePluginMenuController) trayMenu(base []core.MenuItem, tray map[string]any) []core.MenuItem {
	if controller.direct != nil {
		return controller.direct
	}
	for _, entry := range controller.entries.Get() {
		if entry.Scope != "" {
			continue
		}
		entry := entry
		base = append(base, core.MenuItem{Label: entry.Name + " · " + entry.Label, OnSelect: func() { controller.execute(entry) }})
	}
	handlers := make(map[string]func())
	wire := nativeMenuWire(base, "", handlers)
	signature, _ := json.Marshal([]any{tray, wire})
	if !controller.pending && !controller.closed {
		controller.pending = true
		snapshot := string(signature)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			store, err := openPluginLibrary()
			var finalTray map[string]any
			var finalMenus []map[string]any
			if err == nil {
				finalTray, finalMenus, err = store.transformTray(ctx, tray, wire)
			}
			controller.cx.Post(func() {
				controller.pending = false
				if controller.closed {
					return
				}
				if err != nil {
					controller.status.Set("插件托盘更新失败：" + err.Error())
					return
				}
				controller.transformed = controller.decodeMenus(finalMenus, handlers, 0)
				controller.fingerprint = snapshot
				if controller.applyTray != nil {
					controller.applyTray(finalTray)
				}
			})
		}()
	}
	if controller.fingerprint == string(signature) && controller.transformed != nil {
		return controller.transformed
	}
	return base
}

func (controller *nativePluginMenuController) setDirect(rows []map[string]any) {
	controller.direct = controller.decodeMenus(rows, map[string]func(){}, 0)
}

func (controller *nativePluginMenuController) decodeMenus(rows []map[string]any, handlers map[string]func(), depth int) []core.MenuItem {
	if depth > 12 {
		return nil
	}
	items := []core.MenuItem{}
	for _, row := range rows {
		if len(items) >= 200 {
			break
		}
		if row["hidden"] == true {
			continue
		}
		label, _ := row["text"].(string)
		if label == "" {
			label, _ = row["label"].(string)
		}
		event, _ := row["event"].(string)
		checked, _ := row["checked"].(bool)
		checkable, _ := row["checkable"].(bool)
		disabled, _ := row["disabled"].(bool)
		item := core.MenuItem{Label: label, Separator: row["type"] == "separator", Checked: checked, Checkable: checkable, Disabled: disabled}
		item.OnSelect = handlers[event]
		if item.OnSelect == nil && strings.HasPrefix(event, "plugin-callback:") {
			parts := strings.SplitN(strings.TrimPrefix(event, "plugin-callback:"), ":", 2)
			if len(parts) == 2 {
				file, id := parts[0], parts[1]
				item.OnSelect = func() {
					controller.run(func(ctx context.Context) (string, error) {
						return runPluginMenuCallback(ctx, file, id, nil)
					}, controller.status.Set)
				}
			}
		}
		raw, _ := json.Marshal(row["children"])
		var children []map[string]any
		if json.Unmarshal(raw, &children) == nil {
			item.Items = controller.decodeMenus(children, handlers, depth+1)
		}
		if item.OnSelect == nil && !item.Separator && len(item.Items) == 0 {
			item.Disabled = true
		}
		items = append(items, item)
	}
	return items
}
