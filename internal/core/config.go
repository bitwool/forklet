package core

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/bitwool/forklet/internal/model"
	"github.com/bitwool/forklet/internal/sub"
)

const (
	DefaultHealthURL      = "https://cp.cloudflare.com/generate_204"
	DefaultExpectedStatus = "204"
)

// RenderSubscription describes one enabled, non-conflicting subscription to render into Mihomo config.
type RenderSubscription struct {
	ID           string
	Port         int
	ProviderPath string
}

// RenderConfig generates the single-process Mihomo configuration adhering strictly to M1 findings:
// - loopback-only mixed listeners with udp=false
// - per-subscription select gate defaulting to REJECT
// - per-subscription url-test with explicit empty-fallback: REJECT and string expected-status
// - IN-NAME routing plus final MATCH,REJECT fallback
func RenderConfig(apiPort int, secret, healthURL string, subs []RenderSubscription) ([]byte, error) {
	if healthURL == "" {
		healthURL = DefaultHealthURL
	}

	listeners := make([]map[string]any, 0, len(subs))
	providers := make(map[string]any, len(subs))
	groups := make([]map[string]any, 0, len(subs)*2)
	rules := make([]string, 0, len(subs)+1)

	for _, s := range subs {
		inName := InputName(s.ID)
		provName := ProviderName(s.ID)
		gateName := GateName(s.ID)
		autoName := AutoName(s.ID)

		listeners = append(listeners, map[string]any{
			"name":   inName,
			"type":   "mixed",
			"listen": "127.0.0.1",
			"port":   s.Port,
			"udp":    false,
			"proxy":  gateName,
		})

		providers[provName] = map[string]any{
			"type": "file",
			"path": s.ProviderPath,
			"health-check": map[string]any{
				"enable":          true,
				"url":             healthURL,
				"expected-status": DefaultExpectedStatus,
				"interval":        300,
				"timeout":         5000,
				"lazy":            false,
			},
		}

		groups = append(groups,
			map[string]any{
				"name":    gateName,
				"type":    "select",
				"proxies": []string{"REJECT", autoName},
				"use":     []string{provName},
			},
			map[string]any{
				"name":            autoName,
				"type":            "url-test",
				"use":             []string{provName},
				"url":             healthURL,
				"expected-status": DefaultExpectedStatus,
				"interval":        300,
				"tolerance":       50,
				"empty-fallback":  "REJECT",
			},
		)

		rules = append(rules, fmt.Sprintf("IN-NAME,%s,%s", inName, gateName))
	}

	rules = append(rules, "MATCH,REJECT")

	doc := map[string]any{
		"mode":                "rule",
		"allow-lan":           false,
		"ipv6":                false,
		"log-level":           "warning",
		"external-controller": fmt.Sprintf("127.0.0.1:%d", apiPort),
		"secret":              secret,
		"dns":                 map[string]any{"enable": false},
		"tun":                 map[string]any{"enable": false},
		"profile":             map[string]any{"store-selected": false},
		"listeners":           listeners,
		"proxy-providers":     providers,
		"proxy-groups":        groups,
		"rules":               rules,
	}

	return yaml.Marshal(doc)
}

// WriteProviderFile atomically writes a sanitized subscription node list to disk.
// If the target file already contains identical bytes, the disk write is skipped.
func WriteProviderFile(path string, nodes []model.Node) error {
	data, err := sub.MarshalProviderYAML(nodes)
	if err != nil {
		return err
	}
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func InputName(subID string) string    { return "input-" + subID }
func ProviderName(subID string) string { return "provider-" + subID }
func GateName(subID string) string     { return "gate-" + subID }
func AutoName(subID string) string     { return "auto-" + subID }
