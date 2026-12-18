package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"strconv"
	"strings"
)

type pluginUIResult struct {
	value any
	err   error
}
type pluginUIOperation struct {
	request pluginUIRequest
	reply   chan pluginUIResult
}

func installPluginUI(app, cx *core.Scope, status *core.Signal[string], showWindow func()) core.Node {
	current := core.NewSignalFunc(cx, (*pluginUIOperation)(nil), nil)
	var queue []*pluginUIOperation
	present := func() {
		if current.Get() == nil && len(queue) > 0 {
			current.Set(queue[0])
			queue = queue[1:]
		}
	}
	finish := func(operation *pluginUIOperation, value any, err error) {
		select {
		case operation.reply <- pluginUIResult{value, err}:
		default:
		}
		if current.Get() == operation {
			current.Set(nil)
			present()
		}
	}
	setPluginHostCallbacks(pluginHostCallbacks{
		Notify: func(ctx context.Context, id, title, body string) error {
			reply := make(chan error, 1)
			cx.Post(func() {
				err := cx.ShowNotification(core.Notification{ID: "plugin:" + id, Title: title, Body: body}, func(shown bool) {
					if !shown {
						status.Set(title + " · " + body)
					}
					reply <- nil
				})
				if err != nil {
					reply <- err
				}
			})
			select {
			case err := <-reply:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		Interact: func(ctx context.Context, request pluginUIRequest) (any, error) {
			if request.Kind == "component-update" || request.Kind == "component-close" {
				reply := make(chan pluginUIResult, 1)
				cx.Post(func() {
					id, _ := request.Options["id"].(string)
					raw := request.Options["component"]
					var spec nativeComponentSpec
					var err error
					if request.Kind == "component-update" {
						spec, err = parseNativeComponent(raw)
						id = spec.ID
					}
					if err != nil {
						reply <- pluginUIResult{err: err}
						return
					}
					matched := false
					operations := append([]*pluginUIOperation{}, queue...)
					if operation := current.Get(); operation != nil {
						operations = append(operations, operation)
					}
					for _, operation := range operations {
						existing, _ := parseNativeComponent(operation.request.Options["component"])
						if existing.ID != id {
							continue
						}
						matched = true
						if request.Kind == "component-update" {
							operation.request.Options["component"] = raw
							if current.Get() == operation {
								current.Set(operation)
							}
						} else {
							if current.Get() == operation {
								finish(operation, map[string]any{"closed": true}, nil)
							} else {
								for i, item := range queue {
									if item == operation {
										queue = append(queue[:i], queue[i+1:]...)
										break
									}
								}
								operation.reply <- pluginUIResult{value: map[string]any{"closed": true}}
							}
						}
						break
					}
					reply <- pluginUIResult{value: matched}
				})
				select {
				case result := <-reply:
					return result.value, result.err
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			operation := &pluginUIOperation{request: request, reply: make(chan pluginUIResult, 1)}
			cx.Post(func() {
				if len(queue) >= 8 {
					operation.reply <- pluginUIResult{err: errors.New("等待中的插件交互过多")}
					return
				}
				queue = append(queue, operation)
				present()
				showWindow()
			})
			select {
			case result := <-operation.reply:
				return result.value, result.err
			case <-ctx.Done():
				cx.Post(func() {
					if current.Get() == operation {
						finish(operation, nil, ctx.Err())
					} else {
						for index, item := range queue {
							if item == operation {
								queue = append(queue[:index], queue[index+1:]...)
								break
							}
						}
					}
				})
				return nil, ctx.Err()
			}
		},
		OpenURI: func(ctx context.Context, address string) error {
			reply := make(chan bool, 1)
			cx.Post(func() { cx.OpenURL(address, func(opened bool) { reply <- opened }) })
			select {
			case opened := <-reply:
				if !opened {
					return errors.New("无法打开插件链接")
				}
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		ShowWindow: func(ctx context.Context) error { cx.Post(showWindow); return ctx.Err() },
	})
	app.Run(func() {
		app.OnQuit(func(context.Context) {
			setPluginHostCallbacks(pluginHostCallbacks{})
			operations := queue
			if operation := current.Get(); operation != nil {
				operations = append(operations, operation)
			}
			queue = nil
			current.Set(nil)
			for _, operation := range operations {
				select {
				case operation.reply <- pluginUIResult{err: errors.New("应用已退出")}:
				default:
				}
			}
		})
	})
	return core.Dynamic(func(scope *core.Scope) core.Node {
		operation := current.Get()
		if operation == nil {
			return core.Stack{}
		}
		request := operation.request
		if request.Kind == "component" || request.Kind == "vue" {
			spec, err := parseNativeComponent(request.Options["component"])
			if err != nil {
				return core.Text{Content: err.Error(), Role: core.RoleButton, OnPress: func(core.PressEvent) { finish(operation, nil, err) }}
			}
			return core.Stack{Children: []core.Node{core.Text{Content: spec.Title, Style: core.Style{FontSize: 20}}, renderNativePluginComponent(scope, spec, func(value any) { finish(operation, value, nil) }), core.Text{Content: "关闭插件界面", Role: core.RoleButton, Style: core.Style{Padding: core.All(8)}, OnPress: func(core.PressEvent) { finish(operation, map[string]any{"closed": true}, nil) }}}}
		}
		button := func(label string, action func()) core.Node {
			return core.Text{Content: tr(label), Role: core.RoleButton, Style: core.Style{Padding: core.All(8)}, OnPress: func(core.PressEvent) { action() }}
		}
		nodes := []core.Node{core.Text{Content: request.Title, Style: core.Style{FontSize: 20}}, core.Text{Content: request.Body, Style: core.Style{FontSize: 14}}}
		failure := core.NewSignal(scope, "")
		if request.Kind == "form" {
			type fieldValue struct {
				key, kind string
				text      *core.Signal[string]
				checked   *core.Signal[bool]
			}
			var values []fieldValue
			initial, _ := request.Initial.(map[string]any)
			for _, field := range request.Fields {
				key, _ := field["key"].(string)
				if key == "" {
					key, _ = field["name"].(string)
				}
				if key == "" {
					key, _ = field["id"].(string)
				}
				if key == "" {
					continue
				}
				label, _ := field["title"].(string)
				if label == "" {
					label, _ = field["label"].(string)
				}
				if label == "" {
					label = key
				}
				kind, _ := field["type"].(string)
				if kind == "" {
					kind, _ = field["component"].(string)
				}
				value := field["value"]
				if candidate, ok := initial[key]; ok {
					value = candidate
				}
				entry := fieldValue{key: key, kind: kind}
				if kind == "checkbox" || kind == "switch" {
					checked, _ := value.(bool)
					entry.checked = core.NewSignal(scope, checked)
					nodes = append(nodes, base.Checkbox{Label: label, Checked: entry.checked.Get, OnChange: entry.checked.Set})
				} else {
					text := ""
					if value != nil {
						text = fmt.Sprint(value)
					}
					entry.text = core.NewSignal(scope, text)
					nodes = append(nodes, core.Input{Placeholder: label, Value: entry.text.Get, OnChange: entry.text.Set, Style: core.Style{Padding: core.All(8)}})
				}
				values = append(values, entry)
			}
			nodes = append(nodes, button("确定", func() {
				result := make(map[string]any)
				for _, field := range values {
					if field.checked != nil {
						result[field.key] = field.checked.Get()
					} else if field.kind == "number" {
						value, err := strconv.ParseFloat(strings.TrimSpace(field.text.Get()), 64)
						if err != nil {
							failure.Set(field.key + "：请输入数字")
							return
						}
						result[field.key] = value
					} else {
						result[field.key] = field.text.Get()
					}
				}
				finish(operation, result, nil)
			}))
		} else if request.Kind == "confirm" {
			nodes = append(nodes, button("确定", func() { finish(operation, true, nil) }), button("取消", func() { finish(operation, false, nil) }))
		} else if request.Kind == "alert" {
			nodes = append(nodes, button("确定", func() { finish(operation, nil, nil) }))
		} else if request.Kind == "single" || request.Kind == "multi" {
			options, _ := request.Options["options"].([]any)
			if len(options) == 0 {
				options, _ = request.Options["items"].([]any)
			}
			if len(options) == 0 {
				options, _ = request.Initial.([]any)
			}
			type choice struct {
				value   any
				checked *core.Signal[bool]
			}
			var choices []choice
			for _, option := range options {
				label := fmt.Sprint(option)
				value := option
				if item, ok := option.(map[string]any); ok {
					if title, ok := item["label"].(string); ok {
						label = title
					}
					value = item["value"]
				}
				if request.Kind == "single" {
					selected := value
					nodes = append(nodes, button(label, func() { finish(operation, selected, nil) }))
				} else {
					checked := core.NewSignal(scope, false)
					choices = append(choices, choice{value, checked})
					nodes = append(nodes, base.Checkbox{Label: label, Checked: checked.Get, OnChange: checked.Set})
				}
			}
			if request.Kind == "multi" {
				nodes = append(nodes, button("确定", func() {
					selected := []any{}
					for _, choice := range choices {
						if choice.checked.Get() {
							selected = append(selected, choice.value)
						}
					}
					finish(operation, selected, nil)
				}))
			}
		} else {
			initial := ""
			if request.Initial != nil {
				initial = fmt.Sprint(request.Initial)
			}
			value := core.NewSignal(scope, initial)
			nodes = append(nodes, core.Input{Placeholder: request.Title, Value: value.Get, OnChange: value.Set, Style: core.Style{Padding: core.All(8)}}, button("确定", func() { finish(operation, value.Get(), nil) }))
		}
		if request.Kind != "confirm" && request.Kind != "alert" {
			nodes = append(nodes, button("取消", func() { finish(operation, nil, errors.New("用户取消了插件交互")) }))
		}
		nodes = append(nodes, core.Text{ContentFunc: failure.Get, Style: core.Style{FontSize: 13}})
		return core.Stack{Style: core.Style{Padding: core.All(16), Gap: 8}, Children: nodes}
	})
}
