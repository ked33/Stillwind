package main

import (
	"encoding/json"
	"errors"
	"strings"
)

type nativeComponentNode struct {
	Type     string                `json:"type"`
	Text     string                `json:"text,omitempty"`
	Props    map[string]any        `json:"props,omitempty"`
	Children []nativeComponentNode `json:"children,omitempty"`
}
type nativeComponentSpec struct {
	ID    string              `json:"id"`
	Title string              `json:"title,omitempty"`
	Root  nativeComponentNode `json:"root"`
}

func nativeComponentKind(name string) string {
	name = strings.ToLower(name)
	for _, prefix := range []string{"el-", "a-", "n-"} {
		name = strings.TrimPrefix(name, prefix)
	}
	switch name {
	case "input", "textarea", "inputnumber", "input-number", "textinput":
		return "input"
	case "checkbox", "switch":
		return "checkbox"
	case "select", "dropdown", "radiogroup", "radio-group":
		return "select"
	case "table", "datatable", "data-table":
		return "table"
	case "button":
		return "button"
	case "text", "span", "label", "p", "h1", "h2", "h3", "pre", "code", "strong", "option", "table-column", "tablecolumn", "a":
		return "text"
	case "div", "section", "form", "row", "column", "stack", "template", "dialog", "modal", "card", "ul", "ol", "li", "fieldset", "thead", "tbody", "tr", "td", "th":
		return "container"
	case "br", "hr":
		return "separator"
	}
	return ""
}

func parseNativeComponent(value any) (nativeComponentSpec, error) {
	var spec nativeComponentSpec
	data, err := json.Marshal(value)
	if err != nil || len(data) > 1<<20 {
		return spec, errors.New("插件界面超过 1 MiB 或不能序列化")
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		return spec, errors.New("插件界面组件格式无效")
	}
	if spec.ID == "" || len(spec.ID) > 128 {
		return spec, errors.New("插件界面需要有效 ID")
	}
	count := 0
	var visit func(nativeComponentNode, int) error
	visit = func(node nativeComponentNode, depth int) error {
		count++
		if count > 512 || depth > 20 {
			return errors.New("插件界面超过 512 个节点或 20 层")
		}
		if nativeComponentKind(node.Type) == "" {
			return errors.New("未支持的原生组件：" + node.Type)
		}
		if len(node.Text) > 1<<18 {
			return errors.New("插件文本过长")
		}
		for _, child := range node.Children {
			if err := visit(child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return spec, visit(spec.Root, 0)
}
