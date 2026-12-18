package main

import (
	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
)

func main() {
	status := coreStatus()
	nsgo.Run(func(cx *core.Scope) core.Node {
		palette := cx.Palette()
		return core.Stack{
			Style: core.Style{FlexGrow: 1, Padding: core.All(24), Gap: 12, Background: palette.Background},
			Children: []core.Node{
				core.Text{Content: "Stillwind", Style: core.Style{FontSize: 28, Color: palette.Text}},
				core.Text{Content: status, Style: core.Style{FontSize: 14, Color: palette.Text}},
			},
		}
	}, nsgo.WindowSize(480, 320))
}
