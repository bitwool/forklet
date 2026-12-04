package supervisor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bitwool/forklet/internal/model"
	"github.com/bitwool/forklet/internal/store"
	"github.com/bitwool/forklet/internal/sub"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSupervisorFetchFailureVsValidEmptyMatch(t *testing.T) {
	dir := t.TempDir()
	mode := "ok"
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch mode {
		case "ok":
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("proxies:\n  - {name: JP-1, type: trojan, server: jp.example.com, port: 443, password: p}\n")),
				Request:    r,
			}, nil
		case "invalid":
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("not-a-valid-proxy-doc: true\n")),
				Request:    r,
			}, nil
		case "empty":
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("proxies:\n  - {name: US-1, type: trojan, server: us.example.com, port: 443, password: p}\n")),
				Request:    r,
			}, nil
		default:
			return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
	})

	paths := store.Paths{
		DataDir:      dir,
		ProvidersDir: filepath.Join(dir, "providers"),
		RuntimeDir:   filepath.Join(dir, "runtime"),
		LogsDir:      filepath.Join(dir, "logs"),
		StoreFile:    filepath.Join(dir, "subscriptions.json"),
	}

	sup, err := New(Options{
		Paths:        paths,
		FetchOptions: sub.FetchOptions{Client: &http.Client{Transport: rt}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sup.Stop()

	ctx := context.Background()
	s1, err := sup.UpsertSubscription(ctx, model.Subscription{
		Name:        "Work",
		URL:         "https://sub.example.com/v1/secret",
		Port:        7891,
		FilterRegex: "^JP-",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Valid fetch populates snapshot.
	if err := sup.RefreshSubscription(ctx, s1.ID); err != nil {
		t.Fatalf("refresh ok failed: %v", err)
	}
	_, subs, _ := sup.Snapshot()
	if len(subs) != 1 || len(subs[0].Sub.LastValidNodes) != 1 {
		t.Fatalf("expected 1 valid node, got %+v", subs)
	}

	// 2. Invalid response preserves old config and marks stale fallback.
	mode = "invalid"
	if err := sup.RefreshSubscription(ctx, s1.ID); err == nil {
		t.Fatal("expected invalid response error")
	}
	_, subs, _ = sup.Snapshot()
	if len(subs[0].Sub.LastValidNodes) != 1 || subs[0].HealthState != model.HealthStaleFallback {
		t.Fatalf("expected old config preserved with stale_fallback, got nodes=%d state=%s", len(subs[0].Sub.LastValidNodes), subs[0].HealthState)
	}

	// 3. Valid YAML that matches 0 nodes clears snapshot and marks no_match.
	mode = "empty"
	if err := sup.RefreshSubscription(ctx, s1.ID); err != nil {
		t.Fatalf("valid zero-match should not error: %v", err)
	}
	_, subs, _ = sup.Snapshot()
	if len(subs[0].Sub.LastValidNodes) != 0 || subs[0].HealthState != model.HealthNoMatch || subs[0].GatePassing {
		t.Fatalf("expected zero-match cleared and blocked, got nodes=%d state=%s passing=%v",
			len(subs[0].Sub.LastValidNodes), subs[0].HealthState, subs[0].GatePassing)
	}

	// 4. Editing FilterRegex to match US-1 takes effect immediately from cached compliant nodes (no re-fetch).
	mode = "fail-if-fetched"
	edited := subs[0].Sub
	edited.FilterRegex = "^US-"
	if _, err := sup.UpsertSubscription(ctx, edited); err != nil {
		t.Fatalf("upsert regex failed: %v", err)
	}
	_, subs, _ = sup.Snapshot()
	if len(subs[0].Sub.LastValidNodes) != 1 || subs[0].Sub.LastValidNodes[0].Name != "US-1" {
		t.Fatalf("expected regex edit to re-filter immediately to US-1, got %+v", subs[0].Sub.LastValidNodes)
	}

	// 5. Editing URL clears cached nodes immediately.
	editedURL := subs[0].Sub
	editedURL.URL = "https://other.example.com/v2/sub"
	if _, err := sup.UpsertSubscription(ctx, editedURL); err != nil {
		t.Fatalf("upsert url change failed: %v", err)
	}
	_, subs, _ = sup.Snapshot()
	if len(subs[0].Sub.LastValidNodes) != 0 {
		t.Fatalf("expected URL change to clear cached nodes, got %+v", subs[0].Sub.LastValidNodes)
	}

	// 6. Deleting subscription removes its provider file on disk.
	provFile := filepath.Join(paths.ProvidersDir, "provider-"+s1.ID+".yaml")
	if _, err := os.Stat(provFile); err != nil {
		t.Fatalf("expected provider file %s to exist before delete: %v", provFile, err)
	}
	if err := sup.DeleteSubscription(ctx, s1.ID); err != nil {
		t.Fatalf("delete subscription failed: %v", err)
	}
	if _, err := os.Stat(provFile); !os.IsNotExist(err) {
		t.Fatalf("expected provider file %s removed after delete, got err=%v", provFile, err)
	}
}

func TestSupervisorCrashBackoffStopsAfterMaxAttempts(t *testing.T) {
	dir := t.TempDir()
	paths := store.Paths{
		DataDir:      dir,
		ProvidersDir: filepath.Join(dir, "providers"),
		RuntimeDir:   filepath.Join(dir, "runtime"),
		LogsDir:      filepath.Join(dir, "logs"),
		StoreFile:    filepath.Join(dir, "subscriptions.json"),
	}

	sup, err := New(Options{
		Paths:         paths,
		CrashBackoffs: []time.Duration{10 * time.Millisecond, 10 * time.Millisecond},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sup.Stop()

	ctx := context.Background()
	s1, err := sup.UpsertSubscription(ctx, model.Subscription{
		Name: "Work",
		URL:  "https://sub.example.com/v1",
		Port: 7895,
	})
	if err != nil {
		t.Fatal(err)
	}
	sup.mu.Lock()
	sup.states[s1.ID].listenState = model.ListenListening
	sup.states[s1.ID].gatePassing = true
	sup.mu.Unlock()

	// Trigger 2 crashes within budget + 1 exceeding budget.
	for i := 0; i < 3; i++ {
		sup.handleCoreUnexpectedExit(errors.New("boom"))
		// Wait briefly for the short backoff attempt to clear autoRestarting.
		time.Sleep(35 * time.Millisecond)
	}

	_, subs, _ := sup.Snapshot()
	if len(subs) != 1 {
		t.Fatalf("expected 1 subscription, got %d", len(subs))
	}
	if subs[0].ListenState != model.ListenCoreExited || subs[0].GatePassing {
		t.Fatalf("expected fail-closed core_exited state, got listen=%s passing=%v", subs[0].ListenState, subs[0].GatePassing)
	}
	if !strings.Contains(subs[0].Notice, "已停止自动重启") {
		t.Fatalf("expected notice to report auto-restart stopped after max attempts, got %q", subs[0].Notice)
	}
}
