package main

import (
	"github.com/nsgo-dev/nsgo/core"
	"strings"
)

type workspaceSection struct {
	key, title string
	nodes      []core.Node
}

func buildWorkspaceNavigation(cx *core.Scope, page core.Stack, menus *nativePluginMenuController) core.Node {
	sections := []workspaceSection{{key: "profiles", title: "配置与订阅"}}
	for _, node := range page.Children {
		if marker, ok := node.(core.Text); ok && strings.HasPrefix(marker.TestID, "section:") {
			key := strings.TrimPrefix(marker.TestID, "section:")
			sections = append(sections, workspaceSection{key: key, title: marker.Content})
			continue
		}
		sections[len(sections)-1].nodes = append(sections[len(sections)-1].nodes, node)
	}
	selected := core.NewSignal(cx, sections[0].key)
	children := []core.Node{core.Text{Content: "Stillwind", Style: core.Style{FontSize: 24}}}
	if menus != nil {
		children = append(children, menus.workspaceNode())
	}
	buttons := []core.Node{}
	for _, section := range sections {
		section := section
		buttons = append(buttons, core.Text{Content: tr(section.title), TestID: "navigate:" + section.key, Role: core.RoleButton, Style: core.Style{Padding: core.All(8)}, OnPress: func(core.PressEvent) { selected.Set(section.key) }})
	}
	children = append(children, core.Stack{Style: core.Style{Direction: core.Row, Wrap: core.Wrap, Gap: 4}, Children: buttons})
	children = append(children, core.Dynamic(func(scope *core.Scope) core.Node {
		key := selected.Get()
		for _, section := range sections {
			if section.key == key {
				node := core.Node(core.Stack{Style: page.Style, Children: section.nodes})
				if menus != nil {
					switch key {
					case "profiles":
						node = menus.contextRegion("profiles", node)
					case "rules":
						node = menus.contextRegion("rulesets", node)
					case "tasks":
						node = menus.contextRegion("scheduledtasks", node)
					case "plugins":
						node = menus.contextRegion("plugins", node)
					case "controller":
						node = menus.contextRegion("connections", node)
					}
				}
				return core.Scroll{Style: core.Style{FlexGrow: 1}, Children: []core.Node{node}}
			}
		}
		return core.Stack{}
	}))
	return core.Stack{Style: core.Style{FlexGrow: 1}, Children: children}
}
