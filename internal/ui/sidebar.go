package ui

import (
	"fmt"

	"github.com/vivaui/viva/gfx"
	"github.com/vivaui/viva/ui"
	"github.com/vivaui/viva/ui/card"

	"github.com/bitwool/forklet/internal/buildinfo"
	"github.com/bitwool/forklet/internal/model"
)

type sidebarNavItem struct {
	id    pageID
	hitID gfx.ID
	label string
	icon  gfx.Icon
}

var (
	iconBrandFork = gfx.Icon{
		ViewBox: 24,
		Stroke:  2.2,
		Cap:     gfx.CapRound,
		Join:    gfx.JoinRound,
		Commands: []gfx.PathCommand{
			gfx.MoveTo(6, 4), gfx.LineTo(6, 11),
			gfx.QuadTo(6, 15, 10, 15), gfx.LineTo(18, 15),
			gfx.MoveTo(18, 11), gfx.LineTo(14, 15), gfx.LineTo(18, 19),
			gfx.MoveTo(6, 15), gfx.LineTo(6, 20),
		},
	}

	iconNavHome = gfx.Icon{
		ViewBox: 24,
		Stroke:  1.9,
		Cap:     gfx.CapRound,
		Join:    gfx.JoinRound,
		Commands: []gfx.PathCommand{
			gfx.MoveTo(3, 10.5), gfx.LineTo(12, 3), gfx.LineTo(21, 10.5),
			gfx.MoveTo(5, 9.5), gfx.LineTo(5, 20), gfx.LineTo(19, 20), gfx.LineTo(19, 9.5),
		},
	}

	iconNavSubs = gfx.Icon{
		ViewBox: 24,
		Stroke:  1.9,
		Cap:     gfx.CapRound,
		Join:    gfx.JoinRound,
		Commands: concatPath(
			roundedRectPath(3, 4, 18, 6, 1.5),
			roundedRectPath(3, 14, 18, 6, 1.5),
		),
	}

	iconNavNodes = gfx.Icon{
		ViewBox: 24,
		Stroke:  1.9,
		Cap:     gfx.CapRound,
		Join:    gfx.JoinRound,
		Commands: concatPath(
			circlePath(12, 5, 2.5),
			circlePath(6, 18, 2.5),
			circlePath(18, 18, 2.5),
			[]gfx.PathCommand{
				gfx.MoveTo(12, 7.5), gfx.LineTo(12, 12),
				gfx.LineTo(7.5, 16),
				gfx.MoveTo(12, 12), gfx.LineTo(16.5, 16),
			},
		),
	}

	iconNavCheck = gfx.Icon{
		ViewBox: 24,
		Stroke:  1.9,
		Cap:     gfx.CapRound,
		Join:    gfx.JoinRound,
		Commands: concatPath(
			circlePath(12, 12, 9),
			[]gfx.PathCommand{
				gfx.MoveTo(9, 12), gfx.LineTo(11, 14), gfx.LineTo(15, 10),
			},
		),
	}

	iconNavLogs = gfx.Icon{
		ViewBox: 24,
		Stroke:  1.9,
		Cap:     gfx.CapRound,
		Join:    gfx.JoinRound,
		Commands: []gfx.PathCommand{
			gfx.MoveTo(4, 7), gfx.LineTo(20, 7),
			gfx.MoveTo(4, 12), gfx.LineTo(16, 12),
			gfx.MoveTo(4, 17), gfx.LineTo(18, 17),
		},
	}

	iconNavCore = gfx.Icon{
		ViewBox: 24,
		Stroke:  1.9,
		Cap:     gfx.CapRound,
		Join:    gfx.JoinRound,
		Commands: concatPath(
			roundedRectPath(4, 4, 16, 16, 2),
			roundedRectPath(9, 9, 6, 6, 0.8),
			[]gfx.PathCommand{
				gfx.MoveTo(9, 1), gfx.LineTo(9, 4),
				gfx.MoveTo(15, 1), gfx.LineTo(15, 4),
				gfx.MoveTo(9, 20), gfx.LineTo(9, 23),
				gfx.MoveTo(15, 20), gfx.LineTo(15, 23),
				gfx.MoveTo(1, 9), gfx.LineTo(4, 9),
				gfx.MoveTo(1, 15), gfx.LineTo(4, 15),
				gfx.MoveTo(20, 9), gfx.LineTo(23, 9),
				gfx.MoveTo(20, 15), gfx.LineTo(23, 15),
			},
		),
	}

	sidebarNavItems = []sidebarNavItem{
		{id: pageHome, hitID: gfx.Item(101), label: "首页", icon: iconNavHome},
		{id: pageSubscriptions, hitID: gfx.Item(102), label: "订阅", icon: iconNavSubs},
		{id: pageNodes, hitID: gfx.Item(103), label: "节点", icon: iconNavNodes},
		{id: pageCheck, hitID: gfx.Item(104), label: "端口检测", icon: iconNavCheck},
		{id: pageLogs, hitID: gfx.Item(105), label: "脱敏日志", icon: iconNavLogs},
		{id: pageCore, hitID: gfx.Item(106), label: "内核与审计", icon: iconNavCore},
	}
)

func concatPath(parts ...[]gfx.PathCommand) []gfx.PathCommand {
	total := 0
	for _, p := range parts {
		total += len(p)
	}
	out := make([]gfx.PathCommand, 0, total)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func circlePath(cx, cy, r float32) []gfx.PathCommand {
	const k = 0.55228475
	kr := r * k
	return []gfx.PathCommand{
		gfx.MoveTo(cx+r, cy),
		gfx.CubicTo(cx+r, cy+kr, cx+kr, cy+r, cx, cy+r),
		gfx.CubicTo(cx-kr, cy+r, cx-r, cy+kr, cx-r, cy),
		gfx.CubicTo(cx-r, cy-kr, cx-kr, cy-r, cx, cy-r),
		gfx.CubicTo(cx+kr, cy-r, cx+r, cy-kr, cx+r, cy),
		gfx.ClosePath(),
	}
}

func roundedRectPath(x, y, w, h, r float32) []gfx.PathCommand {
	return []gfx.PathCommand{
		gfx.MoveTo(x+r, y),
		gfx.LineTo(x+w-r, y),
		gfx.QuadTo(x+w, y, x+w, y+r),
		gfx.LineTo(x+w, y+h-r),
		gfx.QuadTo(x+w, y+h, x+w-r, y+h),
		gfx.LineTo(x+r, y+h),
		gfx.QuadTo(x, y+h, x, y+h-r),
		gfx.LineTo(x, y+r),
		gfx.QuadTo(x, y, x+r, y),
		gfx.ClosePath(),
	}
}

func (m *ForkletUI) renderSidebar(c ui.C) {
	railBg := hexColor(0xFA, 0xFB, 0xFD)
	activeBg := hexColor(0xEF, 0xF6, 0xFF)
	activeText := hexColor(0x1D, 0x4E, 0xD8)
	hoverBg := hexColor(0xF1, 0xF5, 0xF9)
	pressedBg := hexColor(0xE2, 0xE8, 0xF0)
	inactiveText := hexColor(0x47, 0x55, 0x69)
	inactiveIcon := hexColor(0x64, 0x74, 0x8B)

	ui.Column(c).Width(212).FillHeight().Pad(12).Gap(4).
		Background(railBg).Border(1, m.theme.Border).Children(func() {
		// Brand header aligned with nav items
		ui.Row(c).FillWidth().PadSides(4, 8, 12, 8).Gap(10).Items(ui.Center).Children(func() {
			ui.Row(c).Size(28, 28).Radius(8).Background(m.theme.Primary).Center().Children(func() {
				ui.Icon(c, iconBrandFork).Size(16, 16).Color(m.theme.PrimaryForeground)
			})
			ui.Column(c).Gap(2).Children(func() {
				ui.Text(c, "Forklet").FontSize(15).Bold().Color(m.theme.Foreground)
				ui.Text(c, "多订阅固定端口").FontSize(11).Muted()
			})
		})

		ui.Divider(c).FillWidth()

		// Left-aligned navigation items
		ui.Column(c).FillWidth().PadSides(8, 0, 0, 0).Gap(4).Children(func() {
			for _, item := range sidebarNavItems {
				active := m.activePage == item.id
				row := ui.Row(c.Key(string(item.id))).FillWidth().
					PadSides(8, 10, 8, 10).Gap(10).Items(ui.Center).Radius(8).
					HitWith(item.hitID, item.label, gfx.HitOptions{
						Role:     gfx.RoleButton,
						Selected: active,
						Cursor:   gfx.PointerCursorHand,
					}).
					Transition()

				if active {
					row = row.Background(activeBg)
				} else {
					row = row.Hover(ui.Look{}.Background(hoverBg)).
						Pressed(ui.Look{}.Background(pressedBg))
				}

				row.Children(func() {
					iconColor := inactiveIcon
					textColor := inactiveText
					if active {
						iconColor = m.theme.Primary
						textColor = activeText
					}

					ic := ui.Icon(c, item.icon).Size(16, 16).Color(iconColor)
					tx := ui.Text(c, item.label).FontSize(13.5).Color(textColor)
					if active {
						tx = tx.Bold()
					} else {
						tx = tx.Weight(gfx.WeightMedium).
							StateFrom(row).Hover(ui.Look{}.Color(m.theme.Foreground))
						ic = ic.StateFrom(row).Hover(ui.Look{}.Color(m.theme.Foreground))
					}
				})

				if row.Clicked() {
					m.activePage = item.id
					m.confirmDeleteID = ""
					m.setToast("", false)
				}
			}
		})

		ui.Spacer(c)

		// Bottom compact telemetry card
		listening, avail := 0, 0
		for _, s := range m.subs {
			if s.ListenState == model.ListenListening {
				listening++
			}
			if s.ListenState == model.ListenListening && s.GatePassing {
				avail++
			}
		}

		card.View(c, card.Spec{Size: card.Small, Flat: true}, func() {
			m.kvRow(c, "监听端口", fmt.Sprintf("%d / %d", listening, len(m.subs)))
			m.kvRow(c, "健康可用", fmt.Sprintf("%d", avail))
			coreText := "未启动"
			if m.coreRT.Running {
				coreText = "运行中"
			} else if m.coreRT.LastExitErr != "" {
				coreText = "已退出"
			}
			m.kvRow(c, "内核", coreText)
			m.kvRow(c, "版本", "v"+buildinfo.Version)
		}).FillWidth()
	})
}
