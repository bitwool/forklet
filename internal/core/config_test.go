package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/bitwool/forklet/internal/model"
)

func TestRenderConfigEnforcesM1Constraints(t *testing.T) {
	raw, err := RenderConfig(54321, "test-secret", "https://cp.cloudflare.com/generate_204", []RenderSubscription{
		{ID: "sub-a", Port: 7891, ProviderPath: "/tmp/a.yaml"},
		{ID: "sub-b", Port: 7892, ProviderPath: "/tmp/b.yaml"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)

	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["allow-lan"] != false || doc["ipv6"] != false {
		t.Fatalf("allow-lan and ipv6 must be false: %v", doc)
	}

	// Verify explicit empty-fallback: REJECT, string expected-status, and MATCH,REJECT.
	for _, must := range []string{
		"empty-fallback: REJECT",
		`expected-status: "204"`,
		"MATCH,REJECT",
		"udp: false",
		"log-level: warning",
	} {
		if !strings.Contains(text, must) && !strings.Contains(text, strings.ReplaceAll(must, `"`, `'`)) {
			t.Fatalf("rendered config missing %q:\n%s", must, text)
		}
	}

	// Verify gate-sub-a defaults to REJECT as first candidate.
	groups := doc["proxy-groups"].([]any)
	foundGateA := false
	for _, g := range groups {
		gm := g.(map[string]any)
		if gm["name"] == "gate-sub-a" {
			foundGateA = true
			proxies := gm["proxies"].([]any)
			if len(proxies) < 2 || proxies[0] != "REJECT" || proxies[1] != "auto-sub-a" {
				t.Fatalf("gate-sub-a proxies = %v, want [REJECT auto-sub-a]", proxies)
			}
		}
	}
	if !foundGateA {
		t.Fatal("gate-sub-a not found in rendered config")
	}
}

func TestEvaluatePerURLHealthIgnoresGlobalAlive(t *testing.T) {
	testURL := "https://cp.cloudflare.com/generate_204"
	// Reproduces M1 Finding 1: Alive=true & global History has delay, but per-URL delay=0.
	p := ProxyState{
		Name:    "shared",
		Alive:   true,
		History: []DelayHistory{{Delay: 12}},
		Extra: map[string]struct {
			History []DelayHistory `json:"history"`
		}{
			testURL: {History: []DelayHistory{{Delay: 0}}},
		},
	}
	if delay, ok, _ := EvaluatePerURLHealth(p, testURL); ok || delay != 0 {
		t.Fatalf("expected unhealthy when per-URL delay=0 despite global alive=true, got ok=%v delay=%d", ok, delay)
	}

	p.Extra[testURL] = struct {
		History []DelayHistory `json:"history"`
	}{History: []DelayHistory{{Delay: 42}}}
	if delay, ok, _ := EvaluatePerURLHealth(p, testURL); !ok || delay != 42 {
		t.Fatalf("expected healthy delay=42, got ok=%v delay=%d", ok, delay)
	}
}

func TestManagerRuntimeNeverBlocksOnLock(t *testing.T) {
	mgr := NewManager("", "", t.TempDir(), DefaultHealthURL, nil, nil)
	mgr.mu.Lock()
	defer mgr.mu.Unlock()

	done := make(chan struct{})
	go func() {
		_ = mgr.Runtime()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Manager.Runtime() blocked while Manager.mu was held")
	}
}

func TestAcquireInstanceLockExclusive(t *testing.T) {
	dir := t.TempDir()
	lock1, err := AcquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("first lock failed: %v", err)
	}
	if _, err := AcquireInstanceLock(dir); err == nil {
		lock1.Release()
		t.Fatal("expected second lock acquisition to fail while first is held")
	}
	lock1.Release()

	lock2, err := AcquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("expected lock acquisition after release to succeed: %v", err)
	}
	lock2.Release()
}

func TestWriteProviderFileSkipsUnchangedContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "provider-a.yaml")
	nodes := []model.Node{{Name: "JP-1", Type: "trojan", Server: "jp.example.com", Port: 443, Fields: map[string]any{"password": "p"}}}

	if err := WriteProviderFile(path, nodes); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	if err := WriteProviderFile(path, nodes); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(past) {
		t.Fatalf("expected unchanged WriteProviderFile to skip disk write, mtime changed from %v to %v", past, info.ModTime())
	}
}
