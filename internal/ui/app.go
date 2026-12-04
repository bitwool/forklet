package ui

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/gfx"
	"github.com/vivaui/viva/ui"
	"github.com/vivaui/viva/ui/card"
	"github.com/vivaui/viva/ui/tag"

	"github.com/bitwool/forklet/internal/autostart"
	"github.com/bitwool/forklet/internal/buildinfo"
	"github.com/bitwool/forklet/internal/model"
	"github.com/bitwool/forklet/internal/store"
	"github.com/bitwool/forklet/internal/supervisor"
)

type pageID string

const (
	pageHome          pageID = "home"
	pageSubscriptions pageID = "subscriptions"
	pageNodes         pageID = "nodes"
	pageCheck         pageID = "check"
	pageLogs          pageID = "logs"
	pageCore          pageID = "core"
)

// ForkletUI owns the Viva desktop window state and dispatches user actions to Supervisor.
type ForkletUI struct {
	sup         *supervisor.Supervisor
	invalidator *app.Invalidator
	theme       gfx.Theme

	activePage      pageID
	selectedSub     string
	logLevel        string
	toastMessage    string
	toastSeq        uint64
	confirmDeleteID string
	busy            bool
	autoStart       bool
	refreshQueued   atomic.Bool

	// Add/Edit Subscription Modal state
	modalOpen  bool
	editingID  string
	formName   string
	formURL    string
	formPort   string
	formRegex  string
	formErrors map[string]string
	formErrAll []string

	// Cached immutable snapshot refreshed on the window thread
	coreRT model.CoreRuntime
	subs   []model.SubRuntime
	logs   []model.LogEntry
}

// New constructs the Viva UI model bound to a Supervisor.
func New(sup *supervisor.Supervisor, invalidator *app.Invalidator) *ForkletUI {
	m := &ForkletUI{
		sup:         sup,
		invalidator: invalidator,
		theme:       buildTheme(),
		activePage:  pageHome,
		logLevel:    "ALL",
		autoStart:   autostart.IsEnabled(),
		formErrors:  map[string]string{},
	}
	m.refreshSnapshot()
	if sup != nil {
		sup.SetOnChange(func() {
			if m.invalidator != nil && m.refreshQueued.CompareAndSwap(false, true) {
				if !m.invalidator.Post(func() {
					m.refreshQueued.Store(false)
					m.refreshSnapshot()
				}) {
					m.refreshQueued.Store(false)
				}
			}
		})
	}
	return m
}

// Refresh pulls the latest immutable snapshot from Supervisor.
// Must be called on the UI window thread.
func (m *ForkletUI) Refresh() {
	m.refreshSnapshot()
}

// BuildAppConfig builds the Viva app.Config ready for app.RunCanvas or app.NewDriver.
func (m *ForkletUI) BuildAppConfig() app.Config {
	page := ui.NewPage(ui.PageConfig{
		View:  m.view,
		Theme: &m.theme,
	})
	return ui.Configure(page, app.Config{
		Title:       "Forklet",
		Width:       1120,
		Height:      740,
		Invalidator: m.invalidator,
	})
}

func buildTheme() gfx.Theme {
	t := gfx.LightTheme()
	// Vibrant yet restrained cobalt blue primary (#2563EB) + soft cool canvas (#F3F6FA)
	t.Primary = hexColor(0x25, 0x63, 0xEB)
	t.PrimaryForeground = hexColor(0xFF, 0xFF, 0xFF)
	t.Background = hexColor(0xF3, 0xF6, 0xFA)
	t.Card = hexColor(0xFF, 0xFF, 0xFF)
	t.Foreground = hexColor(0x0F, 0x17, 0x2A)
	t.MutedForeground = hexColor(0x64, 0x74, 0x8B)
	t.Border = hexColor(0xE2, 0xE8, 0xF0)
	t.Success = hexColor(0x05, 0x96, 0x69)
	t.Danger = hexColor(0xDC, 0x26, 0x26)
	return t
}

func hexColor(r, g, b uint8) gfx.Color {
	return gfx.Color{
		Red:   float32(r) / 255.0,
		Green: float32(g) / 255.0,
		Blue:  float32(b) / 255.0,
		Alpha: 1,
	}
}

func (m *ForkletUI) refreshSnapshot() {
	if m.sup == nil {
		return
	}
	m.coreRT, m.subs, m.logs = m.sup.Snapshot()
	if m.selectedSub == "" && len(m.subs) > 0 {
		m.selectedSub = m.subs[0].Sub.ID
	}
}

func (m *ForkletUI) post(fn func()) {
	if m.invalidator != nil {
		m.invalidator.Post(fn)
		return
	}
	fn()
}

func (m *ForkletUI) setToast(msg string, autoDismiss bool) {
	m.toastSeq++
	seq := m.toastSeq
	m.toastMessage = msg
	if msg == "" || !autoDismiss || m.invalidator == nil {
		return
	}
	time.AfterFunc(4*time.Second, func() {
		m.post(func() {
			if m.toastSeq == seq {
				m.toastMessage = ""
			}
		})
	})
}

func (m *ForkletUI) runAsync(pendingMsg string, work func() string) {
	if m.busy {
		m.setToast("正在执行操作，请稍候...", true)
		return
	}
	if pendingMsg != "" {
		m.setToast(pendingMsg, false)
	}
	m.busy = true
	go func() {
		msg := work()
		m.post(func() {
			m.busy = false
			m.refreshSnapshot()
			if msg != "" {
				m.setToast(msg, true)
			}
		})
	}()
}

// view renders the single-window shell: left navigation rail + right page viewport.
func (m *ForkletUI) view(c ui.C) {
	ui.Row(c).Fill().Background(m.theme.Background).Children(func() {
		m.renderSidebar(c)
		m.renderMainArea(c)
	})
	m.renderSubscriptionModal(c)
}

func (m *ForkletUI) renderMainArea(c ui.C) {
	ui.Column(c).Grow(1).Basis(0).FillHeight().Children(func() {
		// Global core-exited warning bar
		if !m.coreRT.Running && m.coreRT.LastExitErr != "" {
			ui.Row(c).FillWidth().PadSides(10, 20, 10, 20).Items(ui.Center).Gap(12).
				Background(hexColor(0xFE, 0xF2, 0xF2)).Border(1, hexColor(0xFE, 0xCA, 0xCA)).Children(func() {
				ui.Text(c, "内核已退出：受影响订阅已停止服务，未启用任何替代出口。").Color(m.theme.Danger).Bold()
				ui.Spacer(c)
				if ui.Button(c, "重启内核").Destructive().Small().Clicked() {
					m.runAsync("正在重启内核...", func() string {
						if err := m.sup.RestartCore(context.Background()); err != nil {
							return "重启失败: " + err.Error()
						}
						return "内核已重启"
					})
				}
			})
		}

		// Top page header bar
		ui.Row(c).FillWidth().PadSides(16, 24, 12, 24).Items(ui.Center).Gap(12).Children(func() {
			ui.Text(c, m.pageTitle()).FontSize(20).Bold()
			if m.toastMessage != "" {
				tag.View(c, m.toastMessage, tag.Spec{Status: ui.StatusDefault, Size: tag.Small})
			}
			ui.Spacer(c)
			m.renderHeaderActions(c)
		})

		// Scrollable page body
		ui.Scroll(c).Grow(1).Basis(0).FillWidth().Children(func() {
			ui.Column(c).FillWidth().PadSides(4, 24, 24, 24).Gap(16).Children(func() {
				switch m.activePage {
				case pageHome:
					m.renderHomePage(c)
				case pageSubscriptions:
					m.renderSubscriptionsPage(c)
				case pageNodes:
					m.renderNodesPage(c)
				case pageCheck:
					m.renderCheckPage(c)
				case pageLogs:
					m.renderLogsPage(c)
				case pageCore:
					m.renderCorePage(c)
				}
			})
		})
	})
}

func (m *ForkletUI) pageTitle() string {
	switch m.activePage {
	case pageHome:
		return "首页"
	case pageSubscriptions:
		return "订阅"
	case pageNodes:
		return "节点"
	case pageCheck:
		return "端口检测"
	case pageLogs:
		return "脱敏日志"
	case pageCore:
		return "内核与审计"
	default:
		return "Forklet"
	}
}

func (m *ForkletUI) renderHeaderActions(c ui.C) {
	switch m.activePage {
	case pageHome, pageSubscriptions:
		if ui.Button(c, "全部更新").Outline().Small().Clicked() && m.sup != nil {
			m.runAsync("正在更新全部订阅...", func() string {
				okCount, failCount := m.sup.RefreshAll(context.Background())
				if failCount > 0 {
					return fmt.Sprintf("更新完成：成功 %d 条，失败 %d 条", okCount, failCount)
				}
				return fmt.Sprintf("已完成全部订阅更新（%d 条）", okCount)
			})
		}
		if ui.Button(c, "+ 新增订阅").Small().Clicked() {
			m.openAddModal()
		}
	case pageNodes:
		if ui.Button(c, "重新测速").Small().Clicked() && m.sup != nil && m.selectedSub != "" {
			id := m.selectedSub
			m.runAsync("正在测速...", func() string {
				if err := m.sup.ReconcileSubscription(context.Background(), id); err != nil {
					return "测速失败: " + err.Error()
				}
				return "已刷新节点健康状态"
			})
		}
	case pageCheck:
		if ui.Button(c, "检测全部监听端口").Small().Clicked() && m.sup != nil {
			subs := append([]model.SubRuntime(nil), m.subs...)
			m.runAsync("正在检测全部监听端口...", func() string {
				for _, s := range subs {
					if s.ListenState == model.ListenListening {
						_, _ = m.sup.CheckPort(context.Background(), s.Sub.ID)
					}
				}
				return "已完成全部监听端口检测"
			})
		}
	case pageCore:
		if ui.Button(c, "重启内核").Small().Clicked() && m.sup != nil {
			m.runAsync("正在重启内核...", func() string {
				if err := m.sup.RestartCore(context.Background()); err != nil {
					return "重启失败: " + err.Error()
				}
				return "Mihomo 内核已重启"
			})
		}
	}
}

func (m *ForkletUI) renderHomePage(c ui.C) {
	// Row 1: Fixed ports overview + Core contract
	ui.Row(c).FillWidth().Gap(16).Items(ui.Start).Children(func() {
		card.View(c, card.Spec{
			Title:       "固定端口入口",
			Description: "应用侧只需填写一次本机地址，更新或换点均不改变端口。",
			Extra: func() {
				if ui.Button(c, "管理订阅").Ghost().Small().Clicked() {
					m.activePage = pageSubscriptions
				}
			},
		}, func() {
			if len(m.subs) == 0 {
				ui.Text(c, "暂无订阅。请先点击右上角“+ 新增订阅”添加。").Muted()
				return
			}
			for _, s := range m.subs {
				ui.Row(c.Key("home-"+s.Sub.ID)).FillWidth().Items(ui.Center).Gap(8).PadSides(4, 0, 4, 0).Children(func() {
					ui.Text(c, s.Sub.Name).Bold()
					if ui.Button(c, s.Sub.ListenAddr()).Outline().Small().Clicked() {
						copyToClipboard(s.Sub.ListenAddr())
						m.setToast("已复制 "+s.Sub.ListenAddr(), true)
					}
					ui.Spacer(c)
					tag.View(c, listenLabel(s.ListenState), tag.Spec{Status: listenTagStatus(s.ListenState), Size: tag.Small})
					tag.View(c, healthLabel(s.HealthState), tag.Spec{Status: healthTagStatus(s.HealthState), Size: tag.Small})
				})
			}
		}).Grow(3).Basis(0)

		card.View(c, card.Spec{
			Title:       "内核与安全契约",
			Description: "不接管系统代理、不启用 TUN、故障自动阻断。",
			Extra: func() {
				if ui.Button(c, "审计").Ghost().Small().Clicked() {
					m.activePage = pageCore
				}
			},
		}, func() {
			coreStatus := "未启动"
			if m.coreRT.Running {
				coreStatus = fmt.Sprintf("运行中 (PID %d)", m.coreRT.PID)
			}
			m.kvRow(c, "内核状态", coreStatus)
			m.kvRow(c, "系统代理 / TUN", "未接管 · 已关闭")
			m.kvRow(c, "故障保护", "自动阻断 · 禁止直连")
			auditText := "待启动"
			if m.coreRT.Running {
				if m.coreRT.AuditOK {
					auditText = "通过（仅本机回环）"
				} else {
					auditText = "异常"
				}
			}
			m.kvRow(c, "监听审计", auditText)
		}).Grow(2).Basis(0)
	})

	// Row 2: Alerts & Onboarding flow
	card.View(c, card.Spec{
		Title:       "需关注的异常与阻断",
		Description: "监听中不等于可用；无健康节点或零匹配时自动阻断流量。",
	}, func() {
		alertCount := 0
		for _, s := range m.subs {
			if s.Notice == "" && s.HealthState != model.HealthAllFailed && s.HealthState != model.HealthNoMatch && s.ListenState != model.ListenConflict {
				continue
			}
			alertCount++
			ui.Row(c.Key("alert-" + s.Sub.ID)).FillWidth().Items(ui.Center).Gap(8).Children(func() {
				ui.Text(c, s.Sub.Name).Bold()
				tag.View(c, routeFriendlyLabel(s), tag.Spec{Status: ui.StatusDanger, Size: tag.Small})
				if s.Notice != "" {
					ui.Text(c, s.Notice).Muted()
				}
				ui.Spacer(c)
				if ui.Button(c, "查看节点").Ghost().Small().Clicked() {
					m.selectedSub = s.Sub.ID
					m.activePage = pageNodes
				}
			})
		}
		if alertCount == 0 {
			ui.Text(c, "当前没有异常或被阻断的订阅。首次使用流程：新增订阅 → 更新解析 → 启用 → 端口检测 → 将地址填入应用。").Muted()
		}
	}).FillWidth()
}

func (m *ForkletUI) renderSubscriptionsPage(c ui.C) {
	if len(m.subs) == 0 {
		card.View(c, card.Spec{Title: "尚未添加任何订阅"}, func() {
			ui.Text(c, "点击右上角“+ 新增订阅”填写 HTTPS 订阅地址与固定本机端口。").Muted()
		}).FillWidth()
		return
	}

	for _, s := range m.subs {
		subItem := s
		enabled := subItem.Sub.Enabled
		card.View(c.Key("subcard-"+subItem.Sub.ID), card.Spec{
			Title:       subItem.Sub.Name,
			Description: fmt.Sprintf("%s  ·  ID: %s", subItem.Sub.MaskedURL(), subItem.Sub.ID),
			Extra: func() {
				if ui.Switch(c, &enabled, "启用 "+subItem.Sub.Name).Changed() && m.sup != nil {
					id, next := subItem.Sub.ID, enabled
					m.runAsync("正在切换订阅状态...", func() string {
						if err := m.sup.SetEnabled(context.Background(), id, next); err != nil {
							return "切换失败: " + err.Error()
						}
						if next {
							return fmt.Sprintf("已启用 %s (%s)", subItem.Sub.Name, subItem.Sub.ListenAddr())
						}
						return fmt.Sprintf("已停用 %s，端口已释放", subItem.Sub.Name)
					})
				}
			},
			Footer: func() {
				ui.Row(c).FillWidth().Items(ui.Center).Gap(8).Children(func() {
					ui.Text(c, fmt.Sprintf("原始 %d · 白名单拦截 %d · 匹配 %d",
						subItem.Sub.LastPipeline.RawCount,
						subItem.Sub.LastPipeline.WhitelistDropped,
						subItem.Sub.LastPipeline.MatchedCount)).Muted().FontSize(12)
					ui.Spacer(c)
					if ui.Button(c, "更新").Outline().Small().Clicked() && m.sup != nil {
						m.confirmDeleteID = ""
						id, name := subItem.Sub.ID, subItem.Sub.Name
						m.runAsync("正在更新 "+name+"...", func() string {
							if err := m.sup.RefreshSubscription(context.Background(), id); err != nil {
								return "更新失败: " + err.Error()
							}
							return name + " 已更新并完成白名单过滤"
						})
					}
					if ui.Button(c, "编辑").Outline().Small().Clicked() {
						m.confirmDeleteID = ""
						m.openEditModal(subItem.Sub)
					}
					if m.confirmDeleteID == subItem.Sub.ID {
						if ui.Button(c, "确认删除").Destructive().Small().Clicked() && m.sup != nil {
							id := subItem.Sub.ID
							m.confirmDeleteID = ""
							m.runAsync("正在删除订阅...", func() string {
								if err := m.sup.DeleteSubscription(context.Background(), id); err != nil {
									return "删除失败: " + err.Error()
								}
								return "已删除订阅并释放端口"
							})
						}
						if ui.Button(c, "取消").Ghost().Small().Clicked() {
							m.confirmDeleteID = ""
						}
					} else if ui.Button(c, "删除").Ghost().Small().Color(m.theme.Danger).Clicked() && m.sup != nil {
						m.confirmDeleteID = subItem.Sub.ID
					}
				})
			},
			FooterBorder: true,
		}, func() {
			ui.Row(c).FillWidth().Items(ui.Center).Gap(8).Children(func() {
				if ui.Button(c, "复制 "+subItem.Sub.ListenAddr()).Outline().Small().Clicked() {
					copyToClipboard(subItem.Sub.ListenAddr())
					m.setToast("已复制 "+subItem.Sub.ListenAddr(), true)
				}
				tag.View(c, "入口: "+listenLabel(subItem.ListenState), tag.Spec{Status: listenTagStatus(subItem.ListenState), Size: tag.Small})
				tag.View(c, "状态: "+healthLabel(subItem.HealthState), tag.Spec{Status: healthTagStatus(subItem.HealthState), Size: tag.Small})
				if subItem.Sub.FilterRegex != "" {
					tag.View(c, "正则: "+subItem.Sub.FilterRegex, tag.Spec{Size: tag.Small, Outlined: true})
				}
			})
			if subItem.Notice != "" {
				ui.Text(c, subItem.Notice).Color(m.theme.Danger).FontSize(12)
			}
		}).FillWidth()
	}
}

func (m *ForkletUI) renderNodesPage(c ui.C) {
	if len(m.subs) == 0 {
		ui.Text(c, "暂无订阅，请先在“订阅”页添加并更新。").Muted()
		return
	}

	// Subscription selector bar
	ui.Row(c).FillWidth().Gap(8).Children(func() {
		for _, s := range m.subs {
			label := fmt.Sprintf("%s :%d", s.Sub.Name, s.Sub.Port)
			res := tag.View(c.Key("nsel-"+s.Sub.ID), label, tag.Spec{
				Checkable: true,
				Checked:   m.selectedSub == s.Sub.ID,
				Size:      tag.Large,
			})
			if res.Toggled {
				m.selectedSub = s.Sub.ID
			}
		}
	})

	var current *model.SubRuntime
	for i := range m.subs {
		if m.subs[i].Sub.ID == m.selectedSub {
			current = &m.subs[i]
			break
		}
	}
	if current == nil {
		current = &m.subs[0]
		m.selectedSub = current.Sub.ID
	}

	card.View(c, card.Spec{
		Title:       fmt.Sprintf("%s（%s）", current.Sub.Name, current.Sub.ListenAddr()),
		Description: fmt.Sprintf("过滤正则：%s", emptyOr(current.Sub.FilterRegex, "（空，保留全部合规节点）")),
		Extra: func() {
			ui.Row(c).Items(ui.Center).Gap(8).Children(func() {
				if current.Sub.ManualNode != "" {
					subID := current.Sub.ID
					if ui.Button(c, "恢复自动选点").Outline().Small().Clicked() && m.sup != nil {
						m.runAsync("正在恢复自动选点...", func() string {
							if err := m.sup.SelectNode(context.Background(), subID, ""); err != nil {
								return "恢复自动选点失败: " + err.Error()
							}
							return "已恢复自动测速选点"
						})
					}
				}
				status := ui.StatusDanger
				if current.GatePassing {
					status = ui.StatusSuccess
				}
				tag.View(c, routeFriendlyLabel(*current), tag.Spec{Status: status})
			})
		},
		HeaderBorder: true,
	}, func() {
		if len(current.Nodes) == 0 {
			ui.Text(c, "无匹配节点：当前已阻断该端口的全部流量，不会沿用旧节点。").Color(m.theme.Danger)
			return
		}
		if current.Notice != "" {
			ui.Text(c, current.Notice).Color(m.theme.Danger).FontSize(12)
		}
		for _, n := range current.Nodes {
			node := n
			subID := current.Sub.ID
			isManual := current.Sub.ManualNode == node.Name
			ui.Row(c.Key("node-"+node.Name)).FillWidth().Items(ui.Center).Gap(10).PadSides(6, 0, 6, 0).Children(func() {
				ui.Text(c, node.Name).Bold()
				ui.Text(c, fmt.Sprintf("%s · %s:%d", strings.ToUpper(node.Type), node.Server, node.Port)).Muted().FontSize(12)
				ui.Spacer(c)
				if isManual {
					tag.View(c, "手动已选", tag.Spec{Status: ui.StatusSuccess, Size: tag.Small})
				} else if node.Selected {
					tag.View(c, "自动选点中", tag.Spec{Status: ui.StatusSuccess, Size: tag.Small})
				}
				if node.Healthy {
					tag.View(c, fmt.Sprintf("%d ms", node.PerURLDelayMs), tag.Spec{Status: ui.StatusSuccess, Size: tag.Small, Outlined: true})
				} else {
					tag.View(c, emptyOr(node.Reason, "探测失败"), tag.Spec{Status: ui.StatusDanger, Size: tag.Small})
				}
				if !isManual {
					if ui.Button(c, "选择").Outline().Small().Clicked() && m.sup != nil {
						name := node.Name
						m.runAsync("正在切换到 "+name+"...", func() string {
							if err := m.sup.SelectNode(context.Background(), subID, name); err != nil {
								return "切换节点失败: " + err.Error()
							}
							return "已手动选择节点 " + name
						})
					}
				}
			})
		}
	}).FillWidth()
}

func (m *ForkletUI) renderCheckPage(c ui.C) {
	card.View(c, card.Spec{
		Title:       "经固定端口的端到端连接检测",
		Description: "实际经每条订阅的 127.0.0.1:<固定端口> 测试 HTTP、HTTPS CONNECT 与 SOCKS5 TCP 通路，不以单节点探测代替端口检测。",
	}, func() {
		if len(m.subs) == 0 {
			ui.Text(c, "暂无订阅。").Muted()
			return
		}
		for _, s := range m.subs {
			subItem := s
			ui.Row(c.Key("chk-"+subItem.Sub.ID)).FillWidth().Items(ui.Center).Gap(10).PadSides(6, 0, 6, 0).Children(func() {
				ui.Column(c).Width(180).Gap(2).Children(func() {
					ui.Text(c, subItem.Sub.Name).Bold()
					ui.Text(c, subItem.Sub.ListenAddr()).Muted().FontSize(12)
				})
				if subItem.LastPortCheck == nil {
					ui.Text(c, "尚未检测").Muted()
				} else if subItem.LastPortCheck.OK {
					tag.View(c, fmt.Sprintf("通过 · HTTP %dms / CONNECT %dms / SOCKS5 %dms",
						subItem.LastPortCheck.HTTPMs, subItem.LastPortCheck.ConnectMs, subItem.LastPortCheck.SOCKS5Ms),
						tag.Spec{Status: ui.StatusSuccess, Size: tag.Small})
				} else {
					tag.View(c, subItem.LastPortCheck.Summary, tag.Spec{Status: ui.StatusDanger, Size: tag.Small})
				}
				ui.Spacer(c)
				if ui.Button(c, "检测").Outline().Small().Clicked() && m.sup != nil {
					id, name := subItem.Sub.ID, subItem.Sub.Name
					m.runAsync("正在检测 "+name+" 端口...", func() string {
						res, err := m.sup.CheckPort(context.Background(), id)
						if err != nil {
							return "检测出错: " + err.Error()
						}
						return name + ": " + res.Summary
					})
				}
			})
		}
	}).FillWidth()
}

func (m *ForkletUI) renderLogsPage(c ui.C) {
	ui.Row(c).FillWidth().Items(ui.Center).Gap(8).Children(func() {
		for _, lvl := range []string{"ALL", "INFO", "WARN", "ERROR"} {
			res := tag.View(c.Key("lvl-"+lvl), lvl, tag.Spec{Checkable: true, Checked: m.logLevel == lvl})
			if res.Toggled {
				m.logLevel = lvl
			}
		}
		ui.Spacer(c)
		ui.Text(c, "已脱敏：屏蔽完整 URL、凭据与请求明文 · 10 MB × 5 份轮转").Muted().FontSize(12)
	})

	card.View(c, card.Spec{Title: "运行日志"}, func() {
		shown := 0
		for i, e := range m.logs {
			if m.logLevel != "ALL" && e.Level != m.logLevel {
				continue
			}
			shown++
			if shown > 80 {
				break
			}
			line := fmt.Sprintf("%s [%s] sub=%s port=%d %s %s",
				e.Time.Format("15:04:05"), e.Level, emptyOr(e.SubID, "-"), e.Port, e.Event, e.Detail)
			txt := ui.Text(c.Key(fmt.Sprintf("log-%d", i)), line).FontSize(12)
			if e.Level == "ERROR" {
				txt.Color(m.theme.Danger)
			}
		}
		if shown == 0 {
			ui.Text(c, "暂无符合筛选条件的日志记录。").Muted()
		}
	}).FillWidth()
}

func (m *ForkletUI) renderCorePage(c ui.C) {
	// Application settings & build version card
	card.View(c, card.Spec{
		Title:       "应用设置与版本",
		Description: "开机自启通过 macOS 用户 LaunchAgent 管理，仅影响本应用启动，不修改系统代理。",
		Extra: func() {
			auto := m.autoStart
			if ui.Switch(c, &auto, "开机自启").Changed() {
				if err := autostart.SetEnabled(auto); err != nil {
					m.setToast(err.Error(), true)
				} else {
					m.autoStart = auto
					if auto {
						m.setToast("已开启开机自启", true)
					} else {
						m.setToast("已关闭开机自启", true)
					}
				}
			}
		},
	}, func() {
		ui.Row(c).FillWidth().Gap(24).Children(func() {
			ui.Column(c).Grow(1).Basis(0).Gap(4).Children(func() {
				m.kvRow(c, "应用版本", "v"+buildinfo.Version)
			})
			ui.Column(c).Grow(1).Basis(0).Gap(4).Children(func() {
				m.kvRow(c, "打包时间", buildinfo.BuildTime)
			})
			ui.Column(c).Grow(1).Basis(0).Gap(4).Children(func() {
				m.kvRow(c, "开机自启", boolText(m.autoStart, "已开启", "未开启"))
			})
		})
	}).FillWidth()

	ui.Row(c).FillWidth().Gap(16).Items(ui.Start).Children(func() {
		card.View(c, card.Spec{Title: "单进程 Mihomo 托管"}, func() {
			m.kvRow(c, "运行状态", boolText(m.coreRT.Running, "运行中", "未运行"))
			m.kvRow(c, "版本信息", emptyOr(m.coreRT.Version, "未加载"))
			m.kvRow(c, "SHA256", shortHash(m.coreRT.SHA256))
			m.kvRow(c, "进程 PID", fmt.Sprintf("%d", m.coreRT.PID))
			m.kvRow(c, "Controller", emptyOr(m.coreRT.ControllerAddr, "-"))
		}).Grow(1).Basis(0)

		card.View(c, card.Spec{Title: "安全与隔离契约（只读）"}, func() {
			ui.Wrap(c, "• 强制关闭 allow-lan、ipv6、dns、tun 与 profile.store-selected。").FontSize(12)
			ui.Wrap(c, "• 仅提取协议白名单远程节点，拒绝 DIRECT / REJECT / 回环 / dialer-proxy。").FontSize(12)
			ui.Wrap(c, "• 每订阅独立底层闸门默认 REJECT，仅依据 per-URL 探测历史自动放行或闭合。").FontSize(12)
			ui.Wrap(c, "• 应用退出时终止内核子进程并释放全部监听端口。").FontSize(12)
		}).Grow(1).Basis(0)
	})

	card.View(c, card.Spec{
		Title: "进程级 TCP 监听审计",
		Extra: func() {
			if m.coreRT.Running && m.coreRT.AuditOK {
				tag.View(c, "PASS · 仅声明的本机回环端口", tag.Spec{Status: ui.StatusSuccess, Size: tag.Small})
			} else if m.coreRT.AuditErr != "" {
				tag.View(c, m.coreRT.AuditErr, tag.Spec{Status: ui.StatusDanger, Size: tag.Small})
			} else {
				tag.View(c, "0 个监听", tag.Spec{Size: tag.Small})
			}
		},
	}, func() {
		if len(m.coreRT.AuditListeners) == 0 {
			ui.Text(c, "内核未运行，当前无活跃监听端口。").Muted()
			return
		}
		for _, addr := range m.coreRT.AuditListeners {
			ui.Row(c.Key("aud-" + addr)).FillWidth().Items(ui.Center).Children(func() {
				ui.Text(c, addr).Bold()
				ui.Spacer(c)
				tag.View(c, "VERIFIED", tag.Spec{Status: ui.StatusSuccess, Size: tag.Small, Outlined: true})
			})
		}
	}).FillWidth()
}

func (m *ForkletUI) renderSubscriptionModal(c ui.C) {
	title := "新增订阅"
	if m.editingID != "" {
		title = "编辑订阅"
	}
	ui.Modal(c, &m.modalOpen, title, ui.ModalSpec{
		Description: "仅允许 HTTPS 订阅地址与 1024–65535 范围内的唯一固定端口。",
		Width:       500,
	}, func() {
		ui.Column(c).FillWidth().Gap(12).Children(func() {
			if len(m.formErrAll) > 0 {
				ui.Column(c).FillWidth().Pad(10).Gap(4).
					Background(hexColor(0xFE, 0xF2, 0xF2)).Border(1, hexColor(0xFE, 0xCA, 0xCA)).Children(func() {
					ui.Text(c, "配置校验未通过，请修正以下问题：").Color(m.theme.Danger).Bold().FontSize(12)
					for i, msg := range m.formErrAll {
						ui.Text(c.Key(fmt.Sprintf("ferr-%d", i)), "• "+msg).Color(m.theme.Danger).FontSize(12)
					}
				})
			}

			ui.Column(c).FillWidth().Gap(4).Children(func() {
				ui.Text(c, "订阅名称 *").FontSize(12).Bold()
				ui.TextField(c, &m.formName, "订阅名称", "例如：WORK-JP").FillWidth()
				if e := m.formErrors["name"]; e != "" {
					ui.Text(c, e).Color(m.theme.Danger).FontSize(11)
				}
			})

			ui.Column(c).FillWidth().Gap(4).Children(func() {
				ui.Text(c, "HTTPS 订阅地址 *").FontSize(12).Bold()
				ui.TextField(c, &m.formURL, "HTTPS 订阅地址", "https://sub.example.com/v1/nodes").FillWidth()
				if e := m.formErrors["url"]; e != "" {
					ui.Text(c, e).Color(m.theme.Danger).FontSize(11)
				}
			})

			ui.Column(c).FillWidth().Gap(4).Children(func() {
				ui.Text(c, "固定本机端口 (127.0.0.1) *").FontSize(12).Bold()
				ui.TextField(c, &m.formPort, "固定本机端口", "7891").FillWidth()
				if e := m.formErrors["port"]; e != "" {
					ui.Text(c, e).Color(m.theme.Danger).FontSize(11)
				}
			})

			ui.Column(c).FillWidth().Gap(4).Children(func() {
				ui.Text(c, "节点名称过滤正则（可选）").FontSize(12).Bold()
				ui.TextField(c, &m.formRegex, "节点名称过滤正则", "留空保留全部合规节点").FillWidth()
				if e := m.formErrors["filter_regex"]; e != "" {
					ui.Text(c, e).Color(m.theme.Danger).FontSize(11)
				}
			})
		})
	}, func() {
		if ui.Button(c, "取消").Outline().Clicked() {
			m.modalOpen = false
		}
		if ui.Button(c, "保存订阅").Clicked() {
			m.submitSubscriptionForm()
		}
	})
}

func (m *ForkletUI) openAddModal() {
	m.editingID = ""
	m.formName = ""
	m.formURL = ""
	m.formPort = strconv.Itoa(m.nextSuggestedPort())
	m.formRegex = ""
	m.formErrors = map[string]string{}
	m.formErrAll = nil
	m.modalOpen = true
}

func (m *ForkletUI) openEditModal(sub model.Subscription) {
	m.editingID = sub.ID
	m.formName = sub.Name
	m.formURL = sub.URL
	m.formPort = strconv.Itoa(sub.Port)
	m.formRegex = sub.FilterRegex
	m.formErrors = map[string]string{}
	m.formErrAll = nil
	m.modalOpen = true
}

func (m *ForkletUI) submitSubscriptionForm() {
	port, _ := strconv.Atoi(strings.TrimSpace(m.formPort))
	input := model.Subscription{
		ID:          m.editingID,
		Name:        m.formName,
		URL:         m.formURL,
		Port:        port,
		FilterRegex: strings.TrimSpace(m.formRegex),
	}

	existing := make([]model.Subscription, 0, len(m.subs))
	for _, s := range m.subs {
		existing = append(existing, s.Sub)
	}
	if errs := store.ValidateSubscription(input, existing); len(errs) > 0 {
		m.formErrors = map[string]string{}
		m.formErrAll = nil
		for _, e := range errs {
			m.formErrors[e.Field] = e.Message
			m.formErrAll = append(m.formErrAll, e.Message)
		}
		return
	}

	isNew := m.editingID == ""
	m.modalOpen = false
	if m.sup != nil {
		name := strings.TrimSpace(m.formName)
		pending := "正在保存 " + name + "..."
		if isNew {
			pending = "正在保存并拉取 " + name + "..."
		}
		m.runAsync(pending, func() string {
			saved, err := m.sup.UpsertSubscription(context.Background(), input)
			if err != nil {
				return "保存失败: " + err.Error()
			}
			m.post(func() { m.selectedSub = saved.ID })
			if isNew {
				if err := m.sup.RefreshSubscription(context.Background(), saved.ID); err != nil {
					return fmt.Sprintf("已保存 %s，但首次拉取失败: %s", saved.Name, err.Error())
				}
				return fmt.Sprintf("已保存并完成首次解析：%s", saved.Name)
			}
			return "已保存订阅 " + saved.Name
		})
	} else {
		m.setToast("已保存订阅 "+strings.TrimSpace(m.formName), true)
	}
}

func (m *ForkletUI) nextSuggestedPort() int {
	used := map[int]bool{}
	for _, s := range m.subs {
		used[s.Sub.Port] = true
	}
	for p := 7891; p <= 65535; p++ {
		if !used[p] {
			return p
		}
	}
	return 7891
}

func (m *ForkletUI) kvRow(c ui.C, k, v string) {
	ui.Row(c).FillWidth().Items(ui.Center).Children(func() {
		ui.Text(c, k).Muted().FontSize(12)
		ui.Spacer(c)
		ui.Text(c, v).FontSize(12).Bold()
	})
}

func listenLabel(st model.ListenState) string {
	switch st {
	case model.ListenListening:
		return "监听中"
	case model.ListenStarting:
		return "启动中"
	case model.ListenConflict:
		return "端口冲突"
	case model.ListenCoreExited:
		return "内核退出"
	default:
		return "已停用"
	}
}

func listenTagStatus(st model.ListenState) ui.Status {
	switch st {
	case model.ListenListening:
		return ui.StatusSuccess
	case model.ListenStarting:
		return ui.StatusWarning
	case model.ListenConflict, model.ListenCoreExited:
		return ui.StatusDanger
	default:
		return ui.StatusDefault
	}
}

func healthLabel(st model.HealthState) string {
	switch st {
	case model.HealthAvailable:
		return "可用"
	case model.HealthTesting:
		return "测速中"
	case model.HealthNoMatch:
		return "无匹配节点"
	case model.HealthAllFailed:
		return "全部测速失败"
	case model.HealthStaleFallback:
		return "更新失败·旧配置"
	case model.HealthConflict:
		return "未绑定"
	case model.HealthCoreExited:
		return "不可用"
	default:
		return "未服务"
	}
}

func healthTagStatus(st model.HealthState) ui.Status {
	switch st {
	case model.HealthAvailable:
		return ui.StatusSuccess
	case model.HealthTesting, model.HealthStaleFallback:
		return ui.StatusWarning
	case model.HealthNoMatch, model.HealthAllFailed, model.HealthConflict, model.HealthCoreExited:
		return ui.StatusDanger
	default:
		return ui.StatusDefault
	}
}

func routeFriendlyLabel(s model.SubRuntime) string {
	if s.ListenState == model.ListenStarting {
		return "启动中（正在初始化端口）"
	}
	if s.ListenState == model.ListenCoreExited {
		return "已阻断（内核已退出）"
	}
	if !s.Sub.Enabled {
		return "已停用（端口已释放）"
	}
	if s.ListenState == model.ListenConflict {
		return "未服务（端口冲突）"
	}
	if s.HealthState == model.HealthNoMatch {
		return "已阻断（无匹配节点）"
	}
	if !s.GatePassing {
		if s.Sub.ManualNode != "" {
			return "已阻断（所选节点不可用）"
		}
		return "已阻断（无健康节点）"
	}
	if s.Sub.ManualNode != "" {
		return "放行中（已选 · " + s.Sub.ManualNode + "）"
	}
	if s.SelectedNode != "" {
		return "放行中（自动选点 · " + s.SelectedNode + "）"
	}
	return "放行中（自动选点）"
}

func copyToClipboard(text string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "pbcopy")
		cmd.Stdin = strings.NewReader(text)
		_ = cmd.Run()
	}()
}

func emptyOr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func boolText(b bool, yes, no string) string {
	if b {
		return yes
	}
	return no
}

func shortHash(h string) string {
	if len(h) <= 16 {
		return emptyOr(h, "-")
	}
	return h[:8] + "..." + h[len(h)-6:]
}
