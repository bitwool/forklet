package logx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSanitizeRedactsURLsAndSecrets(t *testing.T) {
	in := "fetch failed https://sub.example.com/v1/secret?token=abc123 Bearer mytopsecret password=hunter2"
	out := Sanitize(in)
	for _, forbidden := range []string{"secret?token=abc123", "mytopsecret", "hunter2"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("sensitive string %q leaked in %q", forbidden, out)
		}
	}
	if !strings.Contains(out, "https://sub.example.com/***") {
		t.Fatalf("expected host-only masked URL in %q", out)
	}
}

func TestRotationLimitsFilesAndSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	logger, err := New(path, 120, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()

	for i := range 20 {
		logger.Info("sub-a", 7891, "fetch", strings.Repeat("x", 40)+string(rune('a'+(i%26))))
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Active file + at most 3 rotated files = 4 files max.
	if len(entries) > 4 {
		t.Fatalf("expected at most 4 files (1 active + 3 rotated), got %d", len(entries))
	}
	if len(logger.Entries()) != 20 {
		t.Fatalf("expected 20 in-memory entries, got %d", len(logger.Entries()))
	}
}
