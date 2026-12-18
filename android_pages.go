package main

import (
	"context"
	"encoding/json"
	"github.com/nsgo-dev/nsgo/core"
	"runtime"
)

func appendAndroidFiles(page *core.Stack, actions nativePageActions) {
	if runtime.GOOS != "android" {
		return
	}
	cx := actions.View
	button := func(label string, action func()) core.Node {
		return core.Text{Content: tr(label), Role: core.RoleButton, Style: core.Style{Padding: core.All(8)}, OnPress: func(core.PressEvent) { action() }}
	}
	page.Children = append(page.Children, core.Text{Content: "Android 文件导入导出", TestID: "section:android-files"},
		button("从系统文件选择器导入配置", func() {
			cx.CallHost("stillwind.files.pick", nil, func(value any, err error) {
				if err != nil {
					actions.Status.Set(err.Error())
					return
				}
				var result struct {
					Text string `json:"text"`
				}
				text, _ := value.(string)
				if json.Unmarshal([]byte(text), &result) != nil {
					actions.Status.Set("文件内容无效")
					return
				}
				actions.ChangeLibrary(func(ctx context.Context, library *profileLibrary) error {
					return library.addClipboard(ctx, result.Text, "", "文件导入")
				}, "已导入系统文件")
			})
		}),
		button("用系统文件选择器导出当前配置", func() {
			path := actions.Profile()
			actions.Run(func(context.Context) (string, error) { data, err := readProfileBytes(path); return string(data), err }, func(text string) {
				data, _ := json.Marshal(map[string]any{"text": text})
				cx.CallHost("stillwind.files.export", string(data), func(_ any, err error) {
					if err != nil {
						actions.Status.Set(err.Error())
					} else {
						actions.Status.Set("配置已导出")
					}
				})
			})
		}),
		button("申请系统通知权限", func() {
			cx.RequestNotificationPermission(func(permission core.NotificationPermission) {
				actions.Status.Set("通知权限：" + permission.String())
			})
		}),
	)
}
