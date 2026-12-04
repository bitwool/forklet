package autostart

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetEnabledAtWritesAndRemovesPlist(t *testing.T) {
	dir := t.TempDir()
	plist := filepath.Join(dir, "dev.forklet.app.plist")

	if err := setEnabledAt(plist, true, "/Applications/Forklet.app/Contents/MacOS/Forklet"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(plist)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "<string>dev.forklet.app</string>") ||
		!strings.Contains(text, "/Applications/Forklet.app/Contents/MacOS/Forklet") ||
		!strings.Contains(text, "<string>--background</string>") ||
		!strings.Contains(text, "<key>RunAtLoad</key>") {
		t.Fatalf("unexpected plist content:\n%s", text)
	}

	if err := setEnabledAt(plist, false, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(plist); !os.IsNotExist(err) {
		t.Fatalf("expected plist removed, got err=%v", err)
	}
}

func TestAutostartRejectsTemporaryPathsAndValidatesTarget(t *testing.T) {
	dir := t.TempDir()
	plist := filepath.Join(dir, "dev.forklet.app.plist")

	for _, bad := range []string{
		"/private/var/folders/xx/yy/T/AppTranslocation/1234/d/Forklet.app/Contents/MacOS/Forklet",
		"/Volumes/Forklet/Forklet.app/Contents/MacOS/Forklet",
	} {
		if err := setEnabledAt(plist, true, bad); err == nil {
			t.Fatalf("expected temporary path %q to be rejected", bad)
		}
	}

	fakeExe := filepath.Join(dir, "Forklet")
	if err := os.WriteFile(fakeExe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := setEnabledAt(plist, true, fakeExe); err != nil {
		t.Fatal(err)
	}
	if !isEnabledAt(plist) {
		t.Fatal("expected isEnabledAt=true when target executable exists")
	}
	if err := os.Remove(fakeExe); err != nil {
		t.Fatal(err)
	}
	if isEnabledAt(plist) {
		t.Fatal("expected isEnabledAt=false when target executable no longer exists")
	}
}
