package main

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"gopkg.in/yaml.v3"
)

func appendNativeEditors(page *core.Stack, actions nativePageActions) {
	cx, status := actions.View, actions.Status
	section := core.NewSignal(cx, "general")
	loadedPath := core.NewSignal(cx, "")
	preview := core.NewSignal(cx, "")
	profileNumber := core.NewSignal(cx, "")
	profileList := core.NewSignal(cx, "")
	type fieldState struct {
		text    *core.Signal[string]
		enabled *core.Signal[bool]
	}
	states := make(map[string]fieldState)
	for _, fields := range nativeEditorFields {
		for _, field := range fields {
			states[field.Path] = fieldState{core.NewSignal(cx, ""), core.NewSignal(cx, false)}
		}
	}
	button := func(label string, fn func()) core.Node {
		return core.Text{Content: tr(label), Role: core.RoleButton, Style: core.Style{Padding: core.All(8)}, OnPress: func(core.PressEvent) { fn() }}
	}
	input := func(label string, value *core.Signal[string], multiline bool) core.Node {
		return core.Input{Placeholder: tr(label), Value: value.Get, OnChange: value.Set, Multiline: multiline, Style: core.Style{Padding: core.All(8)}}
	}
	current := func() string {
		if actions.Profile != nil {
			return actions.Profile()
		}
		return loadedPath.Get()
	}
	hydrate := func(path string, data []byte) {
		var root yaml.Node
		if err := yaml.Unmarshal(data, &root); err != nil || len(root.Content) != 1 {
			status.Set("无法读取配置字段")
			return
		}
		for _, name := range nativeEditorSections {
			for key, value := range nativeEditorRead(root.Content[0], name) {
				state := states[key]
				state.text.Set(value.Text)
				state.enabled.Set(value.Enabled)
			}
		}
		loadedPath.Set(path)
		preview.Set(string(data))
		status.Set("已载入配置编辑器：" + filepath.Base(path))
	}
	load := func() {
		path := current()
		var data []byte
		actions.Run(func(context.Context) (string, error) {
			if path == "" {
				return "", errors.New("请先选择配置")
			}
			var err error
			data, err = readProfileBytes(path)
			return path, err
		}, func(path string) { hydrate(path, data) })
	}
	save := func(label string, edit func(*yaml.Node) error) {
		path := loadedPath.Get()
		if path == "" || path != current() {
			status.Set("请先载入当前选中的配置")
			return
		}
		actions.ChangeLibrary(func(_ context.Context, library *profileLibrary) error { return library.editCopy(path, label, edit) }, "已创建并选中配置副本："+label)
	}
	page.Children = append(page.Children, core.Text{Content: "专用配置编辑器", TestID: "section:editors", Style: core.Style{FontSize: 22}},
		input("要选择的配置编号", profileNumber, false), button("读取编辑器配置列表", func() {
			actions.Run(func(context.Context) (string, error) {
				library, err := readLibrary()
				if err != nil {
					return "", err
				}
				return library.summary(), nil
			}, profileList.Set)
		}), core.Text{ContentFunc: profileList.Get},
		button("选择配置并载入编辑器", func() {
			number := profileNumber.Get()
			var data []byte
			actions.Run(func(context.Context) (string, error) {
				libraryMu.Lock()
				defer libraryMu.Unlock()
				library, err := readLibrary()
				if err != nil {
					return "", err
				}
				if err := library.selectNumber(number); err != nil {
					return "", err
				}
				if err := library.save(); err != nil {
					return "", err
				}
				path := library.current()
				data, err = readProfileBytes(path)
				return path, err
			}, func(path string) {
				hydrate(path, data)
				if actions.ReloadData != nil {
					actions.ReloadData()
				} else {
					actions.ChangeLibrary(nil, "已选择编辑器配置")
				}
			})
		}),
		button("载入当前配置字段", load), core.Text{ContentFunc: func() string {
			if loadedPath.Get() == "" {
				return "尚未载入配置"
			}
			return "正在编辑：" + filepath.Base(loadedPath.Get())
		}},
	)
	for _, key := range nativeEditorSections {
		name := key
		page.Children = append(page.Children, button(nativeEditorLabels[name], func() { section.Set(name) }))
	}
	groupName := core.NewSignal(cx, "")
	groupType := core.NewSignal(cx, "select")
	members := core.NewSignal(cx, "")
	providers := core.NewSignal(cx, "")
	target := core.NewSignal(cx, "https://www.gstatic.com/generate_204")
	interval := core.NewSignal(cx, "300")
	filter := core.NewSignal(cx, "")
	var loadedGroup string
	advancedPatch := core.NewSignal(cx, "")
	ruleKind := core.NewSignal(cx, "DOMAIN-SUFFIX")
	ruleValue := core.NewSignal(cx, "")
	rulePolicy := core.NewSignal(cx, "DIRECT")
	ruleNumber := core.NewSignal(cx, "")
	noResolve := core.NewSignal(cx, false)
	page.Children = append(page.Children, core.Dynamic(func(scope *core.Scope) core.Node {
		name := section.Get()
		nodes := []core.Node{core.Text{Content: nativeEditorLabels[name], Style: core.Style{FontSize: 20}}}
		if name == "groups" {
			for _, field := range nativeEditorFields["group-options"] {
				field := field
				state := states[field.Path]
				nodes = append(nodes, core.Text{Content: field.Label}, base.Checkbox{Label: "设置此策略组选项", Checked: state.enabled.Get, OnChange: func(value bool) {
					state.enabled.Set(value)
					if value && field.Kind == "bool" && state.text.Get() == "" {
						state.text.Set("false")
					}
				}})
				if field.Kind == "bool" {
					nodes = append(nodes, base.Checkbox{Label: field.Label, Checked: func() bool { return state.text.Get() == "true" }, OnChange: func(value bool) { state.text.Set(strconv.FormatBool(value)); state.enabled.Set(true) }})
				} else {
					nodes = append(nodes, input(field.Label, state.text, false))
				}
			}
			nodes = append(nodes, input("策略组名称", groupName, false), input("策略组类型 select/url-test/fallback/load-balance/relay", groupType, false), input("显式成员，逗号分隔", members, false), input("节点 Provider，逗号分隔", providers, false), input("健康检查 URL", target, false), input("健康检查间隔（秒）", interval, false), input("Provider 节点过滤正则", filter, false),
				button("读取指定策略组", func() {
					path, id := loadedPath.Get(), groupName.Get()
					var settings map[string]any
					actions.Run(func(context.Context) (string, error) {
						doc, err := openProfileDocument(path)
						if err != nil {
							return "", err
						}
						groups := yamlField(doc.Content[0], "proxy-groups")
						if groups != nil {
							for _, group := range groups.Content {
								if field := yamlField(group, "name"); field != nil && field.Value == id {
									if err := group.Decode(&settings); err != nil {
										return "", err
									}
									return "已读取策略组", nil
								}
							}
						}
						return "", errors.New("未找到策略组")
					}, func(message string) {
						stringValue := func(key string) string { value, _ := settings[key].(string); return value }
						listValue := func(key string) string {
							var values []string
							for _, item := range toNativeArray(settings[key]) {
								if value, ok := item.(string); ok {
									values = append(values, value)
								}
							}
							return strings.Join(values, ",")
						}
						groupType.Set(stringValue("type"))
						members.Set(listValue("proxies"))
						providers.Set(listValue("use"))
						target.Set(stringValue("url"))
						filter.Set(stringValue("filter"))
						if n, ok := settings["interval"].(int); ok {
							interval.Set(strconv.Itoa(n))
						}
						var node yaml.Node
						if err := node.Encode(settings); err == nil {
							for key, value := range nativeEditorRead(&node, "group-options") {
								state := states[key]
								state.text.Set(value.Text)
								state.enabled.Set(value.Enabled)
							}
							loadedGroup = id
						}
						status.Set(message)
					})
				}),
				button("保存策略组到配置副本", func() {
					id, kind, refs, use, url, seconds, pattern := groupName.Get(), groupType.Get(), members.Get(), providers.Get(), target.Get(), interval.Get(), filter.Get()
					options := make(map[string]nativeEditorValue)
					for _, field := range nativeEditorFields["group-options"] {
						state := states[field.Path]
						if state.enabled.Get() || loadedGroup == id {
							options[field.Path] = nativeEditorValue{state.enabled.Get(), state.text.Get()}
						}
					}
					save("策略组编辑", func(root *yaml.Node) error {
						if err := nativeEditorGroup(root, id, kind, refs, use, url, seconds, pattern, false); err != nil {
							return err
						}
						for _, group := range yamlField(root, "proxy-groups").Content {
							if field := yamlField(group, "name"); field != nil && field.Value == id {
								return nativeEditorApply(group, "group-options", options)
							}
						}
						return errors.New("策略组保存失败")
					})
				}),
				button("删除策略组并生成副本", func() {
					id := groupName.Get()
					save("删除策略组", func(root *yaml.Node) error { return nativeEditorGroup(root, id, "", "", "", "", "", "", true) })
				}))
		} else if name == "rules" {
			nodes = append(nodes, base.Checkbox{Label: "IP 规则不解析域名（no-resolve）", Checked: noResolve.Get, OnChange: noResolve.Set})
			nodes = append(nodes, input("规则类型", ruleKind, false), input("规则条件", ruleValue, false), input("目标策略或代理组", rulePolicy, false), input("规则编号（插入留空置顶）", ruleNumber, false))
			for _, operation := range []struct{ key, label string }{{"insert", "插入规则"}, {"replace", "替换规则"}, {"up", "上移规则"}, {"down", "下移规则"}, {"delete", "删除规则"}} {
				op := operation
				nodes = append(nodes, button(op.label, func() {
					kind, value, policy, number := ruleKind.Get(), ruleValue.Get(), rulePolicy.Get(), ruleNumber.Get()
					skipDNS := noResolve.Get()
					save("分流规则编辑", func(root *yaml.Node) error {
						line := ""
						if op.key == "insert" || op.key == "replace" {
							if err := nativeEditorPolicy(root, policy); err != nil {
								return err
							}
							var err error
							line, err = buildRule(kind, value, policy)
							if err != nil {
								return err
							}
							if skipDNS {
								if !strings.HasPrefix(kind, "IP-") && !strings.HasPrefix(kind, "SRC-IP-") && kind != "GEOIP" && kind != "RULE-SET" {
									return errors.New("no-resolve 仅适用于 IP、GEOIP 或 RULE-SET 规则")
								}
								line += ",no-resolve"
							}
						}
						return editRule(root, number, op.key, line)
					})
				}))
			}
		} else {
			for _, field := range nativeEditorFields[name] {
				field := field
				state := states[field.Path]
				nodes = append(nodes, core.Text{Content: field.Label}, base.Checkbox{Label: "使用自定义值（取消后使用核心默认值）", Checked: state.enabled.Get, OnChange: func(value bool) {
					state.enabled.Set(value)
					if value && field.Kind == "bool" && state.text.Get() == "" {
						state.text.Set("false")
					}
				}})
				if field.Kind == "bool" {
					nodes = append(nodes, base.Checkbox{Label: field.Label, Checked: func() bool { return state.text.Get() == "true" }, OnChange: func(value bool) { state.text.Set(strconv.FormatBool(value)); state.enabled.Set(true) }})
				} else {
					nodes = append(nodes, core.Input{Placeholder: field.Label, Value: state.text.Get, OnChange: func(value string) { state.text.Set(value); state.enabled.Set(true) }, Masked: field.Kind == "secret", Multiline: field.Kind == "list" || field.Kind == "mapping" || field.Kind == "prefixes", Style: core.Style{Padding: core.All(8)}})
					for _, choice := range field.Choices {
						choice := choice
						nodes = append(nodes, button(choice, func() { state.text.Set(choice); state.enabled.Set(true) }))
					}
				}
			}
			if name == "advanced" {
				nodes = append(nodes, input("高级附加配置 YAML 映射", advancedPatch, true), button("合并高级附加配置并生成副本", func() {
					text := advancedPatch.Get()
					save("高级附加配置", func(root *yaml.Node) error {
						var patch yaml.Node
						if err := yaml.Unmarshal([]byte(text), &patch); err != nil {
							return err
						}
						if len(patch.Content) != 1 || patch.Content[0].Kind != yaml.MappingNode {
							return errors.New("附加配置需要 YAML 映射")
						}
						return mergeSettings(root, patch.Content[0], 0)
					})
				}))
			}
			nodes = append(nodes, button("保存此分区到配置副本", func() {
				values := make(map[string]nativeEditorValue)
				for _, field := range nativeEditorFields[name] {
					state := states[field.Path]
					values[field.Path] = nativeEditorValue{state.enabled.Get(), state.text.Get()}
				}
				save(nativeEditorLabels[name], func(root *yaml.Node) error { return nativeEditorApply(root, name, values) })
			}))
		}
		return core.Stack{Style: core.Style{Gap: 8, Padding: core.All(12)}, Children: nodes}
	}), button("预览当前选中配置 YAML", func() {
		path := current()
		actions.Run(func(context.Context) (string, error) { data, err := readProfileBytes(path); return string(data), err }, preview.Set)
	}),
		button("校验当前选中配置", func() {
			path := current()
			actions.Run(func(ctx context.Context) (string, error) {
				return "当前配置校验通过", actions.Kernel.validateProfile(ctx, path)
			}, status.Set)
		}), core.Text{ContentFunc: preview.Get, Style: core.Style{FontSize: 12}})
}

func toNativeArray(value any) []any {
	switch values := value.(type) {
	case []any:
		return values
	case []string:
		result := make([]any, len(values))
		for i, value := range values {
			result[i] = value
		}
		return result
	}
	return nil
}
