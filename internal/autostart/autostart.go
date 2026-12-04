package autostart

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const label = "dev.forklet.app"

// PlistPath returns the macOS LaunchAgent plist path for the current user.
func PlistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist"), nil
}

// IsEnabled reports whether the macOS LaunchAgent plist currently exists and points to an existing executable.
func IsEnabled() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	path, err := PlistPath()
	if err != nil {
		return false
	}
	return isEnabledAt(path)
}

func isEnabledAt(plistPath string) bool {
	raw, err := os.ReadFile(plistPath)
	if err != nil {
		return false
	}
	exe := extractProgramArg(raw)
	if exe == "" {
		return false
	}
	info, err := os.Stat(exe)
	return err == nil && !info.IsDir()
}

func extractProgramArg(plistXML []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(plistXML))
	inArray := false
	for {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "array" {
				inArray = true
			} else if inArray && t.Name.Local == "string" {
				var val string
				if err := dec.DecodeElement(&val, &t); err == nil {
					return strings.TrimSpace(val)
				}
				return ""
			}
		case xml.EndElement:
			if t.Name.Local == "array" {
				inArray = false
			}
		}
	}
}

func isTemporaryBundlePath(exe string) bool {
	clean := filepath.Clean(exe)
	return strings.Contains(clean, "/AppTranslocation/") || strings.HasPrefix(clean, "/Volumes/")
}

// SetEnabled installs or removes the user LaunchAgent plist on macOS.
func SetEnabled(enable bool) error {
	if runtime.GOOS != "darwin" {
		return errors.New("开机自启目前仅支持 macOS")
	}
	path, err := PlistPath()
	if err != nil {
		return err
	}
	return setEnabledAt(path, enable, "")
}

func setEnabledAt(plistPath string, enable bool, execOverride string) error {
	if !enable {
		if err := os.Remove(plistPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("移除开机自启配置失败: %w", err)
		}
		return nil
	}

	exe := execOverride
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return fmt.Errorf("定位可执行文件失败: %w", err)
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
	}

	if isTemporaryBundlePath(exe) {
		return errors.New("请先将 Forklet.app 移至「应用程序」文件夹后再开启开机自启")
	}

	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		return err
	}

	var escExe bytes.Buffer
	if err := xml.EscapeText(&escExe, []byte(exe)); err != nil {
		return err
	}

	content := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>--background</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <false/>
</dict>
</plist>
`, label, escExe.String())

	tmp := plistPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return fmt.Errorf("写入开机自启配置失败: %w", err)
	}
	return os.Rename(tmp, plistPath)
}
