package main

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

func renderNativePluginComponent(cx *core.Scope, spec nativeComponentSpec, reply func(any)) core.Node {
	values := make(map[string]func() any)
	text := func(value any) string {
		if value == nil {
			return ""
		}
		return fmt.Sprint(value)
	}
	respond := func(event string) {
		snapshot := make(map[string]any)
		for key, get := range values {
			snapshot[key] = get()
		}
		reply(map[string]any{"event": event, "values": snapshot})
	}
	var render func(nativeComponentNode, string) core.Node
	render = func(node nativeComponentNode, path string) core.Node {
		props := node.Props
		if props == nil {
			props = map[string]any{}
		}
		if props["hidden"] == true {
			return core.Stack{}
		}
		key := text(props["key"])
		if key == "" {
			key = path
		}
		label := text(props["label"])
		if label == "" {
			label = text(props["placeholder"])
		}
		value := props["modelValue"]
		if value == nil {
			value = props["value"]
		}
		change := text(props["onUpdate:modelValue"])
		if change == "" {
			change = text(props["onInput"])
		}
		if change == "" {
			change = text(props["onChange"])
		}
		kind := nativeComponentKind(node.Type)
		var children []core.Node
		for i, child := range node.Children {
			children = append(children, render(child, fmt.Sprintf("%s.%d", path, i)))
		}
		switch kind {
		case "input":
			state := core.NewSignal(cx, text(value))
			values[key] = func() any {
				if props["type"] == "number" || strings.EqualFold(node.Type, "InputNumber") {
					if n, err := strconv.ParseFloat(state.Get(), 64); err == nil {
						return n
					}
				}
				return state.Get()
			}
			disabled, _ := props["disabled"].(bool)
			return core.Input{Value: state.Get, OnChange: func(v string) {
				state.Set(v)
				if change != "" {
					respond(change)
				}
			}, Placeholder: label, Readonly: disabled, Masked: props["type"] == "password", Multiline: strings.EqualFold(node.Type, "textarea") || props["multiline"] == true, Style: core.Style{Padding: core.All(8)}}
		case "checkbox":
			checked, _ := value.(bool)
			if candidate, ok := props["checked"].(bool); ok {
				checked = candidate
			}
			state := core.NewSignal(cx, checked)
			values[key] = func() any { return state.Get() }
			return base.Checkbox{Label: label, Checked: state.Get, OnChange: func(v bool) {
				state.Set(v)
				if change != "" {
					respond(change)
				}
			}}
		case "select":
			state := core.NewSignal(cx, text(value))
			selectedValues := make(map[string]any)
			values[key] = func() any {
				if selected, ok := selectedValues[state.Get()]; ok {
					return selected
				}
				return state.Get()
			}
			options := toNativeArray(props["options"])
			nodes := []core.Node{core.Text{Content: label}}
			for _, option := range options {
				candidate := option
				title := text(option)
				if item, ok := option.(map[string]any); ok {
					candidate = item["value"]
					title = text(item["label"])
					if title == "" {
						title = text(candidate)
					}
				}
				selected, title := text(candidate), title
				selectedValues[selected] = candidate
				nodes = append(nodes, core.Text{ContentFunc: func() string {
					if state.Get() == selected {
						return "● " + title
					}
					return "○ " + title
				}, Role: core.RoleButton, Style: core.Style{Padding: core.All(6)}, OnPress: func(core.PressEvent) {
					state.Set(selected)
					if change != "" {
						respond(change)
					}
				}})
			}
			return core.Stack{Children: nodes}
		case "table":
			rows := toNativeArray(props["data"])
			if rows == nil {
				rows = toNativeArray(props["rows"])
			}
			columns := toNativeArray(props["columns"])
			if len(columns) == 0 {
				for _, child := range node.Children {
					if strings.Contains(strings.ToLower(child.Type), "column") {
						key := child.Props["prop"]
						if key == nil {
							key = child.Props["key"]
						}
						title := child.Props["label"]
						if title == nil {
							title = child.Props["title"]
						}
						columns = append(columns, map[string]any{"key": key, "title": title})
					}
				}
			}
			nodes := []core.Node{}
			keys, titles := []string{}, []string{}
			for _, column := range columns {
				item, _ := column.(map[string]any)
				key := text(item["key"])
				if key == "" {
					key = text(item["dataIndex"])
				}
				title := text(item["title"])
				if title == "" {
					title = key
				}
				keys = append(keys, key)
				titles = append(titles, title)
			}
			nodes = append(nodes, core.Text{Content: strings.Join(titles, " | ")})
			for i, row := range rows {
				if i >= 500 {
					nodes = append(nodes, core.Text{Content: "仅显示前 500 行"})
					break
				}
				item, _ := row.(map[string]any)
				cells := []string{}
				for _, key := range keys {
					cells = append(cells, text(item[key]))
				}
				line := strings.Join(cells, " | ")
				if len(keys) == 0 {
					line = text(row)
				}
				nodes = append(nodes, core.Text{Content: line, Style: core.Style{Padding: core.All(4)}})
			}
			return core.Stack{Children: append(nodes, children...)}
		case "button":
			event := text(props["onClick"])
			if event == "" {
				event = text(props["action"])
			}
			content := node.Text
			if content == "" {
				content = label
			}
			if content == "" {
				for _, child := range node.Children {
					content += child.Text
				}
			}
			return core.Text{Content: content, Role: core.RoleButton, Style: core.Style{Padding: core.All(10)}, OnPress: func(core.PressEvent) {
				if props["disabled"] != true {
					respond(event)
				}
			}}
		case "text":
			content := node.Text
			if content == "" {
				content = text(props["text"])
			}
			if content == "" {
				content = label
			}
			if strings.EqualFold(node.Type, "a") {
				address, _ := props["href"].(string)
				link, err := url.Parse(address)
				if err == nil && (link.Scheme == "https" || link.Scheme == "http") && link.User == nil {
					return core.View{Children: append([]core.Node{core.Text{Content: content}}, children...), Role: core.RoleButton, OnPress: func(core.PressEvent) { cx.OpenURL(address, func(bool) {}) }}
				}
			}
			nodes := []core.Node{core.Text{Content: content, Style: core.Style{Padding: core.All(4)}}}
			return core.Stack{Children: append(nodes, children...)}
		case "separator":
			return core.Text{Content: "─"}
		default:
			return core.Stack{Style: core.Style{Gap: 8, Padding: core.All(4)}, Children: children}
		}
	}
	return render(spec.Root, "root")
}
