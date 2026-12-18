package main

import (
	"context"
	"time"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
)

func main() {
	nsgo.Run(func(cx *core.Scope) core.Node {
		palette := cx.Palette()
		status := core.NewSignal(cx, "请选择本地 YAML 或完整配置订阅")
		source := core.NewSignal(cx, "")
		script := core.NewSignal(cx, "")
		profile := core.NewSignal(cx, "")
		var busy bool
		var kernel coreProcess
		cx.OnQuit(func(context.Context) { kernel.close() })

		run := func(work func(context.Context) (string, error), done func(string)) {
			if busy {
				return
			}
			busy = true
			status.Set("处理中…")
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				defer cancel()
				result, err := work(ctx)
				cx.Post(func() {
					busy = false
					if err != nil {
						status.Set(err.Error())
						return
					}
					done(result)
				})
			}()
		}
		action := func(label string, fn func()) core.Node {
			return core.Text{
				Content: label, Role: core.RoleButton,
				Style: core.Style{Padding: core.All(8), Color: palette.Text},
				OnPress: func(core.PressEvent) { fn() },
			}
		}
		return core.Stack{
			Style: core.Style{FlexGrow: 1, Padding: core.All(24), Gap: 10, Background: palette.Background},
			Children: []core.Node{
				core.Text{Content: "Stillwind", Style: core.Style{FontSize: 28, Color: palette.Text}},
				core.Input{
					Placeholder: "YAML 文件路径或订阅 URL", Value: source.Get,
					OnChange: source.Set,
					Style: core.Style{Padding: core.All(8), Color: palette.Text},
				},
				core.Input{
					Placeholder: "可选 onGenerate JavaScript 文件路径", Value: script.Get,
					OnChange: script.Set,
					Style: core.Style{Padding: core.All(8), Color: palette.Text},
				},
				action("导入配置", func() {
					input, hook := source.Get(), script.Get()
					run(func(ctx context.Context) (string, error) { return importProfile(ctx, input, hook) }, func(path string) {
						profile.Set(path)
						status.Set("已导入配置")
					})
				}),
				action("启动核心", func() {
					path := profile.Get()
					run(func(ctx context.Context) (string, error) {
						return kernel.start(ctx, path, func(message string) {
							cx.Post(func() { status.Set(message) })
						})
					}, status.Set)
				}),
				action("停止核心", func() {
					run(func(context.Context) (string, error) {
						return "已停止", kernel.stop()
					}, status.Set)
				}),
				action("Sub-Store", func() {
					cx.OpenURL("https://sub.xream.eu.org/", func(opened bool) {
						if !opened {
							status.Set("无法打开 Sub-Store")
						}
					})
				}),
				core.Text{ContentFunc: status.Get, Role: core.RoleStatus, Style: core.Style{FontSize: 14, Color: palette.Text}},
			},
		}
	}, nsgo.WindowSize(540, 480))
}
