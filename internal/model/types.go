package model

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// ListenState represents the local fixed-port listener state.
type ListenState string

const (
	ListenStopped    ListenState = "stopped"
	ListenStarting   ListenState = "starting"
	ListenListening  ListenState = "listening"
	ListenConflict   ListenState = "conflict"
	ListenCoreExited ListenState = "core_exited"
)

// HealthState represents node availability independently from ListenState.
type HealthState string

const (
	HealthStopped       HealthState = "stopped"
	HealthTesting       HealthState = "testing"
	HealthAvailable     HealthState = "available"
	HealthNoMatch       HealthState = "no_match"
	HealthAllFailed     HealthState = "all_failed"
	HealthStaleFallback HealthState = "stale_fallback"
	HealthConflict      HealthState = "conflict"
	HealthCoreExited    HealthState = "core_exited"
)

// Node is a sanitized remote proxy node reconstructed via protocol whitelist.
type Node struct {
	Name   string         `json:"name"`
	Type   string         `json:"type"`
	Server string         `json:"server"`
	Port   int            `json:"port"`
	Fields map[string]any `json:"fields"`
}

// PipelineStats records the latest fetch/parse/filter breakdown.
type PipelineStats struct {
	RawCount         int      `json:"raw_count"`
	WhitelistDropped int      `json:"whitelist_dropped"`
	DroppedReasons   []string `json:"dropped_reasons,omitempty"`
	MatchedCount     int      `json:"matched_count"`
	EmptyMatch       bool     `json:"empty_match"`
}

// Subscription is the persisted configuration and last-valid snapshot for one subscription.
type Subscription struct {
	ID                 string        `json:"id"`
	Name               string        `json:"name"`
	URL                string        `json:"url"`
	Port               int           `json:"port"`
	Enabled            bool          `json:"enabled"`
	FilterRegex        string        `json:"filter_regex"`
	ManualNode         string        `json:"manual_node,omitempty"`
	LastCompliantNodes []Node        `json:"last_compliant_nodes,omitempty"`
	LastValidNodes     []Node        `json:"last_valid_nodes,omitempty"`
	LastValidAt        time.Time     `json:"last_valid_at,omitempty"`
	LastFetchAt        time.Time     `json:"last_fetch_at,omitempty"`
	LastFetchErr       string        `json:"last_fetch_err,omitempty"`
	LastPipeline       PipelineStats `json:"last_pipeline"`
}

// MaskedURL returns a redacted representation of the subscription URL safe for UI/logs.
func (s Subscription) MaskedURL() string {
	return MaskURL(s.URL)
}

// ListenAddr returns the fixed loopback address bound for this subscription.
func (s Subscription) ListenAddr() string {
	return fmt.Sprintf("127.0.0.1:%d", s.Port)
}

// MaskURL strips credentials, path segments, and query strings from a URL.
func MaskURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "[redacted-url]"
	}
	return fmt.Sprintf("%s://%s/***", u.Scheme, u.Host)
}

// NodeStatus holds per-node runtime health observed via per-URL extra history.
type NodeStatus struct {
	Name          string `json:"name"`
	Type          string `json:"type"`
	Server        string `json:"server"`
	Port          int    `json:"port"`
	PerURLDelayMs int    `json:"per_url_delay_ms"`
	Healthy       bool   `json:"healthy"`
	Reason        string `json:"reason,omitempty"`
	Selected      bool   `json:"selected"`
}

// PortCheckResult holds end-to-end verification through the subscription's fixed port.
type PortCheckResult struct {
	CheckedAt time.Time `json:"checked_at"`
	OK        bool      `json:"ok"`
	HTTPMs    int       `json:"http_ms"`
	ConnectMs int       `json:"connect_ms"`
	SOCKS5Ms  int       `json:"socks5_ms"`
	Summary   string    `json:"summary"`
	Error     string    `json:"error,omitempty"`
}

// SubRuntime is an immutable snapshot of one subscription's live state for the UI.
type SubRuntime struct {
	Sub           Subscription     `json:"sub"`
	ListenState   ListenState      `json:"listen_state"`
	HealthState   HealthState      `json:"health_state"`
	GatePassing   bool             `json:"gate_passing"`
	SelectedNode  string           `json:"selected_node"`
	Nodes         []NodeStatus     `json:"nodes"`
	LastPortCheck *PortCheckResult `json:"last_port_check,omitempty"`
	Notice        string           `json:"notice,omitempty"`
}

// CoreRuntime is an immutable snapshot of the managed Mihomo core process.
type CoreRuntime struct {
	Running        bool     `json:"running"`
	Version        string   `json:"version"`
	SHA256         string   `json:"sha256"`
	PID            int      `json:"pid"`
	ControllerAddr string   `json:"controller_addr"`
	AuditOK        bool     `json:"audit_ok"`
	AuditListeners []string `json:"audit_listeners"`
	AuditErr       string   `json:"audit_err,omitempty"`
	LastExitErr    string   `json:"last_exit_err,omitempty"`
}

// LogEntry is a redacted structured log record shown in the UI and written to rotating files.
type LogEntry struct {
	Time   time.Time `json:"time"`
	Level  string    `json:"level"`
	SubID  string    `json:"sub_id,omitempty"`
	Port   int       `json:"port,omitempty"`
	Event  string    `json:"event"`
	Detail string    `json:"detail,omitempty"`
}
