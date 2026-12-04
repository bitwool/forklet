package ui

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vivaui/viva/app"

	"github.com/bitwool/forklet/internal/model"
	"github.com/bitwool/forklet/internal/store"
	"github.com/bitwool/forklet/internal/supervisor"
)

func openHeadless(t *testing.T, m *ForkletUI) *app.Driver {
	t.Helper()
	driver, err := app.NewDriver(m.BuildAppConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(driver.Close)
	return driver
}

func clickButton(t *testing.T, driver *app.Driver, name string) {
	t.Helper()
	for _, hit := range driver.Snapshot().Hits {
		if hit.Label == name || strings.HasPrefix(hit.Label, name) {
			b := hit.Bounds
			if err := driver.Click(b.X+b.Width/2, b.Y+b.Height/2); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("control %q not found on screen", name)
}

func showsText(driver *app.Driver, want string) bool {
	for _, lbl := range driver.Snapshot().Labels {
		if strings.Contains(lbl.Value, want) {
			return true
		}
	}
	return false
}

func TestHeadlessSixPageNavigationAndValidation(t *testing.T) {
	dir := t.TempDir()
	sup, err := supervisor.New(supervisor.Options{
		Paths: store.Paths{
			DataDir:      dir,
			ProvidersDir: filepath.Join(dir, "providers"),
			RuntimeDir:   filepath.Join(dir, "runtime"),
			LogsDir:      filepath.Join(dir, "logs"),
			StoreFile:    filepath.Join(dir, "subscriptions.json"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sup.Stop()

	var inv app.Invalidator
	view := New(sup, &inv)
	driver := openHeadless(t, view)

	// 1. Starts on Home page with core contract visible.
	if !showsText(driver, "固定端口入口") || !showsText(driver, "内核与安全契约") {
		t.Fatal("home page missing expected cards")
	}

	// 2. Navigate across all 6 left-rail pages.
	for _, step := range []struct{ nav, expect string }{
		{"订阅", "尚未添加任何订阅"},
		{"节点", "暂无订阅"},
		{"端口检测", "经固定端口的端到端连接检测"},
		{"脱敏日志", "运行日志"},
		{"内核与审计", "进程级 TCP 监听审计"},
		{"首页", "固定端口入口"},
	} {
		clickButton(t, driver, step.nav)
		if !showsText(driver, step.expect) {
			t.Fatalf("after clicking %q, expected %q on screen", step.nav, step.expect)
		}
	}

	// 3. Open Add Subscription modal and submit empty form -> validation error summary appears.
	clickButton(t, driver, "+ 新增订阅")
	clickButton(t, driver, "保存订阅")
	if !showsText(driver, "配置校验未通过") {
		t.Fatal("expected validation error summary when submitting invalid subscription")
	}
}

func TestEarlyOnChangeBeforeWindowOpenDoesNotJamRefreshQueue(t *testing.T) {
	dir := t.TempDir()
	sup, err := supervisor.New(supervisor.Options{
		Paths: store.Paths{
			DataDir:      dir,
			ProvidersDir: filepath.Join(dir, "providers"),
			RuntimeDir:   filepath.Join(dir, "runtime"),
			LogsDir:      filepath.Join(dir, "logs"),
			StoreFile:    filepath.Join(dir, "subscriptions.json"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sup.Stop()

	var inv app.Invalidator
	view := New(sup, &inv)

	// Trigger onChange BEFORE window opens (inv.Post returns false).
	// Previously this permanently jammed refreshQueued=true.
	if _, err := sup.UpsertSubscription(context.Background(), model.Subscription{
		Name: "EarlySub",
		URL:  "https://early.example.com/sub",
		Port: 7899,
	}); err != nil {
		t.Fatal(err)
	}
	if view.refreshQueued.Load() {
		t.Fatal("refreshQueued remained stuck true after closed Invalidator dropped Post")
	}

	view.Refresh()
	if len(view.subs) != 1 || view.subs[0].Sub.Name != "EarlySub" {
		t.Fatalf("expected Refresh to pull latest snapshot, got %+v", view.subs)
	}
}

func TestSidebarNavItemsLeftAligned(t *testing.T) {
	var inv app.Invalidator
	view := New(nil, &inv)
	driver := openHeadless(t, view)

	snap := driver.Snapshot()
	navNames := []string{"首页", "订阅", "节点", "端口检测", "脱敏日志", "内核与审计"}
	var baseX float32 = -1
	for _, name := range navNames {
		found := false
		for _, lbl := range snap.Labels {
			if lbl.Value == name && lbl.Bounds.X < 212 {
				found = true
				if baseX < 0 {
					baseX = lbl.Bounds.X
				} else if lbl.Bounds.X != baseX {
					t.Fatalf("nav label %q X=%.1f does not align with %.1f", name, lbl.Bounds.X, baseX)
				}
				break
			}
		}
		if !found {
			t.Fatalf("sidebar nav label %q not found", name)
		}
	}
}
