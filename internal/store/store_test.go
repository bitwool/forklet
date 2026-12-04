package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/bitwool/forklet/internal/model"
)

func TestValidateSubscription(t *testing.T) {
	existing := []model.Subscription{
		{ID: "sub-1", Name: "Work", URL: "https://a.example/sub", Port: 7891},
	}

	cases := []struct {
		name      string
		sub       model.Subscription
		wantValid bool
	}{
		{
			name:      "valid",
			sub:       model.Subscription{Name: "AI", URL: "https://b.example/sub", Port: 7892, FilterRegex: "^US-"},
			wantValid: true,
		},
		{
			name:      "http rejected",
			sub:       model.Subscription{Name: "HTTP", URL: "http://b.example/sub", Port: 7892},
			wantValid: false,
		},
		{
			name:      "duplicate port rejected",
			sub:       model.Subscription{Name: "Dup", URL: "https://b.example/sub", Port: 7891},
			wantValid: false,
		},
		{
			name:      "out of range port rejected",
			sub:       model.Subscription{Name: "Low", URL: "https://b.example/sub", Port: 80},
			wantValid: false,
		},
		{
			name:      "invalid regex rejected",
			sub:       model.Subscription{Name: "BadRegex", URL: "https://b.example/sub", Port: 7893, FilterRegex: "[unclosed"},
			wantValid: false,
		},
		{
			name:      "updating self port allowed",
			sub:       model.Subscription{ID: "sub-1", Name: "Work Renamed", URL: "https://a.example/sub", Port: 7891},
			wantValid: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := ValidateSubscription(tc.sub, existing)
			if got := len(errs) == 0; got != tc.wantValid {
				t.Fatalf("valid=%v, want %v (errs=%v)", got, tc.wantValid, errs)
			}
		})
	}
}

func TestStorePersistenceAndSnapshotSemantics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "subscriptions.json")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	sub, err := st.Upsert(model.Subscription{
		Name: "Work",
		URL:  "https://sub.example/secret-token",
		Port: 7891,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Truncate(time.Second)
	nodes := []model.Node{{Name: "JP-1", Type: "trojan", Server: "jp.example", Port: 443}}
	if _, err := st.RecordFetchSuccess(sub.ID, nodes, nodes, model.PipelineStats{RawCount: 1, MatchedCount: 1}, now); err != nil {
		t.Fatal(err)
	}

	// Fetch failure must preserve LastValidNodes.
	afterFail, err := st.RecordFetchFailure(sub.ID, "timeout", now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(afterFail.LastValidNodes) != 1 || afterFail.LastFetchErr != "timeout" {
		t.Fatalf("expected last valid nodes preserved on failure, got %+v", afterFail)
	}

	// Valid empty match must replace LastValidNodes with empty slice.
	afterEmpty, err := st.RecordFetchSuccess(sub.ID, nodes, []model.Node{}, model.PipelineStats{RawCount: 1, MatchedCount: 0, EmptyMatch: true}, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(afterEmpty.LastValidNodes) != 0 || !afterEmpty.LastPipeline.EmptyMatch {
		t.Fatalf("expected valid empty match to clear nodes, got %+v", afterEmpty)
	}

	// Re-open from disk to verify atomic persistence.
	st2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := st2.Get(sub.ID)
	if !ok || got.Port != 7891 || got.MaskedURL() != "https://sub.example/***" {
		t.Fatalf("unexpected persisted subscription: %+v (ok=%v)", got, ok)
	}
}

func TestUpsertPreservesEnabledAndClearsCacheOnURLChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "subscriptions.json")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	created, err := st.Upsert(model.Subscription{
		Name: "Work",
		URL:  "https://old.example/sub",
		Port: 7891,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetEnabled(created.ID, true); err != nil {
		t.Fatal(err)
	}
	nodes := []model.Node{{Name: "JP-1", Type: "trojan", Server: "jp.example", Port: 443}}
	if _, err := st.RecordFetchSuccess(created.ID, nodes, nodes, model.PipelineStats{RawCount: 1, MatchedCount: 1}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetManualNode(created.ID, "JP-1"); err != nil {
		t.Fatal(err)
	}

	// Editing name with Enabled=false in input must preserve Enabled=true and cached nodes.
	renamed, err := st.Upsert(model.Subscription{
		ID:      created.ID,
		Name:    "Work-Renamed",
		URL:     "https://old.example/sub",
		Port:    7891,
		Enabled: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !renamed.Enabled || len(renamed.LastValidNodes) != 1 || renamed.ManualNode != "JP-1" {
		t.Fatalf("expected enabled and cached state preserved on rename, got %+v", renamed)
	}

	// Changing URL must clear cached nodes and manual pin while preserving Enabled.
	changed, err := st.Upsert(model.Subscription{
		ID:   created.ID,
		Name: "Work-Renamed",
		URL:  "https://new.example/sub",
		Port: 7891,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !changed.Enabled || len(changed.LastValidNodes) != 0 || len(changed.LastCompliantNodes) != 0 || changed.ManualNode != "" {
		t.Fatalf("expected cached nodes cleared on URL change, got %+v", changed)
	}
}
