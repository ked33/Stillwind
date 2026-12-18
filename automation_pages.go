package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"strings"
)

func appendScopedAutomation(page *core.Stack, actions nativePageActions) {
	cx := actions.View
	name := core.NewSignal(cx, "")
	kind := core.NewSignal(cx, "subscriptions")
	scope := core.NewSignal(cx, "[]")
	cron := core.NewSignal(cx, "")
	notify := core.NewSignal(cx, false)
	input := func(label string, value *core.Signal[string]) core.Node {
		return core.Input{Placeholder: label, Value: value.Get, OnChange: value.Set, Style: core.Style{Padding: core.All(8)}}
	}
	page.Children = append(page.Children, core.Text{Content: "指定资源计划任务", TestID: "section:resource-tasks"},
		input("计划任务名称", name), input("任务种类 subscriptions / rules / plugins / run-plugins", kind), input("资源 ID、来源或名称的 JSON 数组", scope), input("六段 Cron 表达式", cron), base.Checkbox{Label: "任务完成时通知", Checked: notify.Get, OnChange: notify.Set},
		core.Text{Content: "创建指定资源计划任务", Role: core.RoleButton, Style: core.Style{Padding: core.All(8)}, OnPress: func(core.PressEvent) {
			text, action, title, expression := scope.Get(), strings.TrimSpace(kind.Get()), name.Get(), cron.Get()
			show := notify.Get()
			actions.Run(func(_ context.Context) (string, error) {
				return actions.Scheduler.change(func(tasks []scheduledTask) ([]scheduledTask, error) {
					if len(tasks) >= 100 {
						return nil, errors.New("计划任务超过 100 条")
					}
					if err := validateTaskCron(expression); err != nil {
						return nil, err
					}
					var names []string
					if json.Unmarshal([]byte(text), &names) != nil {
						return nil, errors.New("资源范围需要 JSON 字符串数组")
					}
					if _, err := resourceSelection(names); err != nil {
						return nil, err
					}
					task := scheduledTask{Name: title, Expression: expression, Notify: show}
					switch action {
					case "subscriptions":
						task.SubscriptionSources = names
					case "rules":
						task.RuleSetNames = names
					case "plugins":
						task.RefreshPlugins = true
						task.PluginFiles = names
					case "run-plugins":
						task.RunPlugins = true
						task.PluginFiles = names
					default:
						return nil, errors.New("未知任务种类")
					}
					return append(tasks, task), nil
				})
			}, func(message string) {
				actions.Status.Set(message)
				if actions.ReloadData != nil {
					actions.ReloadData()
				}
			})
		}},
	)
}
