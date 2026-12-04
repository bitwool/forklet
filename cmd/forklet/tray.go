package main

import (
	"context"
	"fmt"
	"math"

	"github.com/vivaui/viva/app"

	"github.com/bitwool/forklet/internal/model"
	"github.com/bitwool/forklet/internal/supervisor"
)

// buildStatusIcon generates a crisp 36x36 monochrome template icon (a minimalist
// Y-fork representing fixed-port subscription isolation) for the macOS menu bar.
func buildStatusIcon() app.StatusIcon {
	const size = 36
	rgba := make([]byte, size*size*4)

	setAlpha := func(x, y int, a float64) {
		if x < 0 || x >= size || y < 0 || y >= size || a <= 0 {
			return
		}
		if a > 1 {
			a = 1
		}
		idx := (y*size + x) * 4
		cur := float64(rgba[idx+3]) / 255.0
		if a > cur {
			rgba[idx+3] = uint8(math.Round(a * 255))
		}
	}

	drawSegment := func(x1, y1, x2, y2, radius float64) {
		dx, dy := x2-x1, y2-y1
		lenSq := dx*dx + dy*dy
		for y := 0; y < size; y++ {
			for x := 0; x < size; x++ {
				px, py := float64(x)+0.5, float64(y)+0.5
				var t float64
				if lenSq > 0 {
					t = ((px-x1)*dx + (py-y1)*dy) / lenSq
					if t < 0 {
						t = 0
					} else if t > 1 {
						t = 1
					}
				}
				cx, cy := x1+t*dx, y1+t*dy
				dist := math.Hypot(px-cx, py-cy)
				cov := radius + 0.7 - dist
				if cov > 0 {
					setAlpha(x, y, cov)
				}
			}
		}
	}

	drawDisc := func(cx, cy, radius float64) {
		for y := 0; y < size; y++ {
			for x := 0; x < size; x++ {
				dist := math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy)
				cov := radius + 0.7 - dist
				if cov > 0 {
					setAlpha(x, y, cov)
				}
			}
		}
	}

	// Vertical stem from bottom up to fork junction.
	drawSegment(18, 29, 18, 17, 1.9)
	// Left and right isolated port branches.
	drawSegment(18, 17, 10, 9, 1.9)
	drawSegment(18, 17, 26, 9, 1.9)
	// Endpoint nodes.
	drawDisc(10, 9, 3.3)
	drawDisc(26, 9, 3.3)
	drawDisc(18, 29, 2.8)

	return app.StatusIcon{
		Size:     size,
		RGBA:     rgba,
		Template: true,
	}
}

func buildTrayMenu(sup *supervisor.Supervisor, showWindow func(), quitApp func()) []app.MenuItem {
	statusTitle := "Forklet · 内核未运行"
	if sup != nil {
		coreRT, subs, _ := sup.Snapshot()
		listening, avail := 0, 0
		for _, s := range subs {
			if s.ListenState == model.ListenListening {
				listening++
				if s.GatePassing {
					avail++
				}
			}
		}
		if coreRT.Running {
			statusTitle = fmt.Sprintf("Forklet · 运行中（%d/%d 端口可用）", avail, listening)
		} else if coreRT.LastExitErr != "" {
			statusTitle = "Forklet · 内核已退出"
		} else {
			statusTitle = fmt.Sprintf("Forklet · 待机（共 %d 条订阅）", len(subs))
		}
	}

	return []app.MenuItem{
		{ID: "status", Title: statusTitle, Disabled: true},
		{Separator: true},
		{
			ID:       "show",
			Title:    "打开 Forklet 主窗口",
			OnSelect: showWindow,
		},
		{
			ID:    "refresh",
			Title: "更新全部订阅",
			OnSelect: func() {
				if sup != nil {
					go sup.RefreshAll(context.Background())
				}
			},
		},
		{Separator: true},
		{
			ID:       "quit",
			Title:    "退出 Forklet",
			OnSelect: quitApp,
		},
	}
}
