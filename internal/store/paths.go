package store

import (
	"os"
	"path/filepath"
	"runtime"
)

// Paths holds resolved runtime directories for data, providers, core config, and logs.
type Paths struct {
	DataDir      string
	ProvidersDir string
	RuntimeDir   string
	LogsDir      string
	StoreFile    string
}

// ResolvePaths determines Forklet's writable directories.
// If FORKLET_DATA_DIR is set, all data and logs live under that directory (useful for tests).
// Otherwise on macOS it follows standard ~/Library/Application Support/Forklet and ~/Library/Logs/Forklet.
func ResolvePaths() (Paths, error) {
	if override := os.Getenv("FORKLET_DATA_DIR"); override != "" {
		abs, err := filepath.Abs(override)
		if err != nil {
			return Paths{}, err
		}
		return buildPaths(abs, filepath.Join(abs, "logs")), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, err
	}

	if runtime.GOOS == "darwin" {
		dataDir := filepath.Join(home, "Library", "Application Support", "Forklet")
		logsDir := filepath.Join(home, "Library", "Logs", "Forklet")
		return buildPaths(dataDir, logsDir), nil
	}

	cfgDir, err := os.UserConfigDir()
	if err != nil {
		cfgDir = filepath.Join(home, ".config")
	}
	dataDir := filepath.Join(cfgDir, "forklet")
	return buildPaths(dataDir, filepath.Join(dataDir, "logs")), nil
}

func buildPaths(dataDir, logsDir string) Paths {
	runtimeDir := filepath.Join(dataDir, "runtime")
	return Paths{
		DataDir:      dataDir,
		ProvidersDir: filepath.Join(runtimeDir, "providers"),
		RuntimeDir:   runtimeDir,
		LogsDir:      logsDir,
		StoreFile:    filepath.Join(dataDir, "subscriptions.json"),
	}
}

// Ensure creates all required directories with owner-only permissions.
func (p Paths) Ensure() error {
	for _, dir := range []string{p.DataDir, p.ProvidersDir, p.RuntimeDir, p.LogsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// ResolveMihomoBinary finds the Mihomo binary in priority order:
// 1. FORKLET_MIHOMO_BIN environment variable
// 2. macOS .app bundle relative path: ../Resources/core/mihomo
func ResolveMihomoBinary() string {
	if env := os.Getenv("FORKLET_MIHOMO_BIN"); env != "" {
		return env
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	bundled := filepath.Join(filepath.Dir(exe), "..", "Resources", "core", "mihomo")
	if info, err := os.Stat(bundled); err == nil && !info.IsDir() {
		return bundled
	}
	return ""
}
