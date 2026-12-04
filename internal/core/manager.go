package core

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bitwool/forklet/internal/logx"
	"github.com/bitwool/forklet/internal/model"
)

const (
	ExpectedVersion = "1.19.34"
	// PinnedDarwinArm64SHA256 is the SHA256 of the uncompressed mihomo-darwin-arm64-v1.19.34 binary
	// (the official .gz release asset SHA256 is 1a7a20eca63fbbaec90137717465bfde488d0db2a3a79b8fadebf9b2545b6e4c).
	PinnedDarwinArm64SHA256 = "a55a9073f9b7b1fa596a82c034d2dae3407ec34732102b6e42c5513ce3033f34"
)

var versionRe = regexp.MustCompile(`(?i)\bmihomo(?: meta)? v?1\.19\.34\b`)

type verifyCacheEntry struct {
	expectedSHA string
	size        int64
	modTimeUnix int64
	version     string
	sha256      string
}

var (
	verifyCacheMu sync.Mutex
	verifyCache   = map[string]verifyCacheEntry{}
)

// VerifyBinary checks the Mihomo binary SHA256 (when expectedSHA256 is non-empty) and version string.
// Results are cached in memory keyed by path, expected SHA256, file size, and mtime.
func VerifyBinary(binPath, expectedSHA256 string) (string, string, error) {
	if binPath == "" {
		return "", "", errors.New("未找到 Mihomo 内核二进制（请设置 FORKLET_MIHOMO_BIN 或使用打包版）")
	}
	info, err := os.Stat(binPath)
	if err != nil {
		return "", "", fmt.Errorf("打开内核失败: %w", err)
	}

	verifyCacheMu.Lock()
	if cached, ok := verifyCache[binPath]; ok &&
		cached.expectedSHA == expectedSHA256 &&
		cached.size == info.Size() &&
		cached.modTimeUnix == info.ModTime().UnixNano() {
		verifyCacheMu.Unlock()
		return cached.version, cached.sha256, nil
	}
	verifyCacheMu.Unlock()

	f, err := os.Open(binPath)
	if err != nil {
		return "", "", fmt.Errorf("打开内核失败: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", "", fmt.Errorf("计算内核校验值失败: %w", err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if expectedSHA256 != "" && !strings.EqualFold(sum, expectedSHA256) {
		return "", sum, fmt.Errorf("内核 SHA256 校验失败: got %s, want %s", sum, expectedSHA256)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, binPath, "-v").CombinedOutput()
	if err != nil {
		return "", sum, fmt.Errorf("执行内核版本检查失败: %w", err)
	}
	ver := strings.TrimSpace(string(out))
	if !versionRe.MatchString(ver) {
		return ver, sum, fmt.Errorf("内核版本不匹配，期望 Mihomo v%s，实际 %q", ExpectedVersion, ver)
	}

	verifyCacheMu.Lock()
	verifyCache[binPath] = verifyCacheEntry{
		expectedSHA: expectedSHA256,
		size:        info.Size(),
		modTimeUnix: info.ModTime().UnixNano(),
		version:     ver,
		sha256:      sum,
	}
	verifyCacheMu.Unlock()
	return ver, sum, nil
}

// DelayHistory matches Mihomo controller delay records.
type DelayHistory struct {
	Delay int `json:"delay"`
}

// ProxyState matches Mihomo provider proxy records.
// IMPORTANT (M1 Finding 1): Alive and History are global signals and MUST NOT be used for gating.
// Only Extra[testURL].History reflects per-URL expected-status probe health.
type ProxyState struct {
	Name    string         `json:"name"`
	Alive   bool           `json:"alive"`
	History []DelayHistory `json:"history"`
	Extra   map[string]struct {
		History []DelayHistory `json:"history"`
	} `json:"extra"`
}

// EvaluatePerURLHealth evaluates node health strictly from per-URL Extra[testURL] history.
func EvaluatePerURLHealth(p ProxyState, testURL string) (delayMs int, healthy bool, reason string) {
	st, ok := p.Extra[testURL]
	if !ok || len(st.History) == 0 {
		return 0, false, "尚未完成探测"
	}
	latest := st.History[len(st.History)-1].Delay
	if latest <= 0 {
		return 0, false, "探测失败（未通过状态校验或超时）"
	}
	return latest, true, ""
}

// Manager supervises the single Mihomo child process, controller API, and listener audit.
type Manager struct {
	mu             sync.Mutex
	binPath        string
	expectedSHA256 string
	runtimeDir     string
	healthURL      string
	logger         *logx.Logger
	onUnexpected   func(error)

	cmd        *exec.Cmd
	done       chan struct{}
	stopping   bool
	apiPort    int
	secret     string
	version    string
	sha256     string
	configPath string
	activeSubs map[string]int // subID -> port currently owned by this core process
	client     *http.Client
	auditOK    bool
	auditPorts []string
	auditErr   string
	lastExit   string

	// rtSnap stores an immutable runtime snapshot so UI main-thread Runtime() reads never block on m.mu.
	rtSnap atomic.Pointer[model.CoreRuntime]
}

// NewManager creates a single-process Mihomo manager.
func NewManager(binPath, expectedSHA256, runtimeDir, healthURL string, logger *logx.Logger, onUnexpected func(error)) *Manager {
	if healthURL == "" {
		healthURL = DefaultHealthURL
	}
	mgr := &Manager{
		binPath:        binPath,
		expectedSHA256: expectedSHA256,
		runtimeDir:     runtimeDir,
		healthURL:      healthURL,
		logger:         logger,
		onUnexpected:   onUnexpected,
		activeSubs:     map[string]int{},
		client: &http.Client{
			Transport: &http.Transport{DisableKeepAlives: true},
			Timeout:   8 * time.Second,
		},
	}
	mgr.rtSnap.Store(&model.CoreRuntime{})
	return mgr
}

func (m *Manager) publishRuntimeLocked() {
	rt := model.CoreRuntime{
		Running:     m.cmd != nil,
		Version:     m.version,
		SHA256:      m.sha256,
		AuditOK:     m.auditOK,
		AuditErr:    m.auditErr,
		LastExitErr: m.lastExit,
	}
	if m.cmd != nil && m.cmd.Process != nil {
		rt.PID = m.cmd.Process.Pid
	}
	if m.apiPort > 0 {
		rt.ControllerAddr = fmt.Sprintf("127.0.0.1:%d", m.apiPort)
	}
	if len(m.auditPorts) > 0 {
		rt.AuditListeners = append([]string(nil), m.auditPorts...)
	}
	m.rtSnap.Store(&rt)
}

// Apply synchronizes the running Mihomo process with the desired enabled subscriptions.
// It checks for external port conflicts first (never drifting ports), prefers hot-reload via
// PUT /configs?force=true, falls back to process restart, and runs a process-level TCP audit.
// Returns a map of subID -> conflict error for ports occupied by external processes.
func (m *Manager) Apply(ctx context.Context, desired []RenderSubscription) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	conflicts := map[string]string{}
	if m.cmd == nil {
		cleanupOrphanCore(m.runtimeDir, m.logger)
	}
	usable := make([]RenderSubscription, 0, len(desired))
	for _, s := range desired {
		// If our own running core already owns this port, do not treat it as an external conflict.
		if m.cmd != nil && m.activeSubs[s.ID] == s.Port {
			usable = append(usable, s)
			continue
		}
		if err := checkPortFree(s.Port); err != nil {
			conflicts[s.ID] = fmt.Sprintf("端口 127.0.0.1:%d 已被占用", s.Port)
			if m.logger != nil {
				m.logger.Error(s.ID, s.Port, "port_conflict", "address_already_in_use")
			}
			continue
		}
		usable = append(usable, s)
	}

	if err := os.MkdirAll(m.runtimeDir, 0o700); err != nil {
		return conflicts, err
	}

	// Ensure secret & API port exist before rendering.
	if m.secret == "" {
		var key [24]byte
		if _, err := rand.Read(key[:]); err != nil {
			return conflicts, err
		}
		m.secret = hex.EncodeToString(key[:])
	}
	if m.apiPort == 0 {
		p, err := allocEphemeralPort()
		if err != nil {
			return conflicts, err
		}
		m.apiPort = p
	}

	cfgBytes, err := RenderConfig(m.apiPort, m.secret, m.healthURL, usable)
	if err != nil {
		return conflicts, err
	}
	cfgPath := filepath.Join(m.runtimeDir, "config.yaml")
	if err := os.WriteFile(cfgPath, cfgBytes, 0o600); err != nil {
		return conflicts, err
	}
	m.configPath = cfgPath

	// Try hot-reload if core is already running.
	reloaded := false
	if m.cmd != nil {
		payload, _ := json.Marshal(map[string]string{"path": cfgPath})
		if _, _, err := m.apiLocked(ctx, http.MethodPut, "/configs?force=true", string(payload)); err == nil {
			reloaded = true
			if m.logger != nil {
				m.logger.Info("", 0, "core_reload", fmt.Sprintf("listeners=%d", len(usable)))
			}
		} else if m.logger != nil {
			m.logger.Warn("", 0, "core_reload_fallback", "hot_reload_failed_restarting")
		}
	}

	if !reloaded {
		if err := m.restartLocked(ctx, usable); err != nil {
			return conflicts, err
		}
	}

	m.activeSubs = map[string]int{}
	expectedPorts := []int{m.apiPort}
	for _, s := range usable {
		m.activeSubs[s.ID] = s.Port
		expectedPorts = append(expectedPorts, s.Port)
	}

	m.runAuditLocked(ctx, expectedPorts)
	return conflicts, nil
}

// Restart forces a clean restart of the Mihomo process with the last rendered configuration.
func (m *Manager) Restart(ctx context.Context, desired []RenderSubscription) (map[string]string, error) {
	m.mu.Lock()
	m.stopLocked()
	m.mu.Unlock()
	return m.Apply(ctx, desired)
}

// Stop terminates the Mihomo child process cleanly and releases all ports.
func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked()
}

// Runtime returns a lock-free snapshot of the core process state and latest listener audit.
// Safe to call from the UI main thread while Apply or HealthcheckAndInspect is in progress.
func (m *Manager) Runtime() model.CoreRuntime {
	if snap := m.rtSnap.Load(); snap != nil {
		rt := *snap
		if len(snap.AuditListeners) > 0 {
			rt.AuditListeners = append([]string(nil), snap.AuditListeners...)
		}
		return rt
	}
	return model.CoreRuntime{}
}

// HasActiveSub reports whether the running core already owns the listener for subID on port.
func (m *Manager) HasActiveSub(subID string, port int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cmd != nil && m.activeSubs[subID] == port
}

func (m *Manager) apiEndpoint() (apiPort int, secret string, healthURL string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cmd == nil {
		return 0, "", "", false
	}
	return m.apiPort, m.secret, m.healthURL, true
}

// UpdateProvider asks Mihomo to reload a single file provider without touching other listeners or gates.
func (m *Manager) UpdateProvider(ctx context.Context, subID string) error {
	apiPort, secret, _, ok := m.apiEndpoint()
	if !ok {
		return errors.New("内核未运行")
	}
	_, _, err := m.doAPI(ctx, apiPort, secret, http.MethodPut, "/providers/proxies/"+ProviderName(subID), "")
	return err
}

// HealthcheckAndInspect triggers an active provider healthcheck and inspects per-URL Extra[testURL] history.
func (m *Manager) HealthcheckAndInspect(ctx context.Context, subID string) (nodes []model.NodeStatus, anyHealthy bool, selected string, err error) {
	return m.InspectProvider(ctx, subID, true)
}

// InspectProvider reads per-URL Extra[testURL] history for a provider.
// When forceProbe is false, it avoids redundant active healthchecks (relying on Mihomo's periodic interval),
// falling back to one active probe only if no node has any recorded per-URL history yet.
func (m *Manager) InspectProvider(ctx context.Context, subID string, forceProbe bool) (nodes []model.NodeStatus, anyHealthy bool, selected string, err error) {
	apiPort, secret, healthURL, ok := m.apiEndpoint()
	if !ok {
		return nil, false, "", errors.New("内核未运行")
	}

	prov := ProviderName(subID)
	auto := AutoName(subID)
	triggerProbe := func() error {
		if _, _, hcErr := m.doAPI(ctx, apiPort, secret, http.MethodGet, "/providers/proxies/"+prov+"/healthcheck", ""); hcErr != nil {
			if ctx.Err() != nil {
				return hcErr
			}
			if m.logger != nil {
				m.logger.Warn(subID, 0, "provider_healthcheck_err", hcErr.Error())
			}
		}
		return nil
	}

	if forceProbe {
		if err := triggerProbe(); err != nil {
			return nil, false, "", err
		}
	}

	readState := func() ([]ProxyState, string, map[string]bool, bool, error) {
		_, provBody, err := m.doAPI(ctx, apiPort, secret, http.MethodGet, "/providers/proxies/"+prov, "")
		if err != nil {
			return nil, "", nil, false, err
		}
		var provResp struct {
			Proxies []ProxyState `json:"proxies"`
		}
		if err := json.Unmarshal(provBody, &provResp); err != nil {
			return nil, "", nil, false, err
		}

		_, grpBody, err := m.doAPI(ctx, apiPort, secret, http.MethodGet, "/proxies/"+auto, "")
		if err != nil {
			return nil, "", nil, false, err
		}
		var grpResp struct {
			Now string   `json:"now"`
			All []string `json:"all"`
		}
		if err := json.Unmarshal(grpBody, &grpResp); err != nil {
			return nil, "", nil, false, err
		}
		inGroup := map[string]bool{}
		for _, n := range grpResp.All {
			inGroup[n] = true
		}

		hasAnyHistory := false
		for _, p := range provResp.Proxies {
			if st, ok := p.Extra[healthURL]; ok && len(st.History) > 0 {
				hasAnyHistory = true
				break
			}
		}
		return provResp.Proxies, grpResp.Now, inGroup, hasAnyHistory, nil
	}

	proxies, nowSelected, inGroup, hasAnyHistory, err := readState()
	if err != nil {
		return nil, false, "", err
	}
	if !forceProbe && len(proxies) > 0 && !hasAnyHistory {
		if err := triggerProbe(); err != nil {
			return nil, false, "", err
		}
		proxies, nowSelected, inGroup, _, err = readState()
		if err != nil {
			return nil, false, "", err
		}
	}

	selected = nowSelected
	nodes = make([]model.NodeStatus, 0, len(proxies))
	for _, p := range proxies {
		delay, ok, reason := EvaluatePerURLHealth(p, healthURL)
		if ok && inGroup[p.Name] {
			anyHealthy = true
		}
		nodes = append(nodes, model.NodeStatus{
			Name:          p.Name,
			PerURLDelayMs: delay,
			Healthy:       ok,
			Reason:        reason,
			Selected:      ok && p.Name == selected,
		})
	}
	return nodes, anyHealthy, selected, nil
}

// SetGate switches gate-<subID> to either "REJECT" or auto-<subID>.
func (m *Manager) SetGate(ctx context.Context, subID string, open bool) error {
	target := "REJECT"
	if open {
		target = AutoName(subID)
	}
	return m.SetGateTarget(ctx, subID, target)
}

// SetGateTarget switches gate-<subID> to an explicit target ("REJECT", auto-<subID>, or a node in its own provider).
func (m *Manager) SetGateTarget(ctx context.Context, subID, target string) error {
	apiPort, secret, _, ok := m.apiEndpoint()
	if !ok {
		return errors.New("内核未运行")
	}
	body := fmt.Sprintf(`{"name":%q}`, target)
	_, _, err := m.doAPI(ctx, apiPort, secret, http.MethodPut, "/proxies/"+GateName(subID), body)
	return err
}

func (m *Manager) restartLocked(ctx context.Context, usable []RenderSubscription) error {
	m.stopLocked()

	ver, sum, err := VerifyBinary(m.binPath, m.expectedSHA256)
	if err != nil {
		m.lastExit = err.Error()
		m.publishRuntimeLocked()
		return err
	}
	m.version = ver
	m.sha256 = sum
	m.lastExit = ""
	m.publishRuntimeLocked()

	// Try up to 2 times in case the ephemeral API port is grabbed between check and bind (TOCTOU).
	for attempt := 0; attempt < 2; attempt++ {
		if err := checkPortFree(m.apiPort); err != nil {
			p, allocErr := allocEphemeralPort()
			if allocErr != nil {
				return allocErr
			}
			m.apiPort = p
			cfgBytes, renderErr := RenderConfig(m.apiPort, m.secret, m.healthURL, usable)
			if renderErr != nil {
				return renderErr
			}
			if writeErr := os.WriteFile(m.configPath, cfgBytes, 0o600); writeErr != nil {
				return writeErr
			}
		}

		err = m.startProcessLocked(ctx)
		if err == nil {
			return nil
		}
		// If the process exited immediately and the API port is now busy, retry once with a new API port.
		if attempt == 0 && checkPortFree(m.apiPort) != nil {
			continue
		}
		return err
	}
	return err
}

func (m *Manager) startProcessLocked(ctx context.Context) error {

	cmd := exec.Command(m.binPath, "-d", m.runtimeDir, "-f", m.configPath)
	cmd.Dir = m.runtimeDir
	cmd.Env = []string{
		"HOME=" + m.runtimeDir,
		"PATH=" + os.Getenv("PATH"),
		"TMPDIR=" + m.runtimeDir,
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return err
	}
	_ = pw.Close()

	done := make(chan struct{})
	m.cmd = cmd
	m.done = done
	m.stopping = false
	writePIDFile(m.runtimeDir, cmd.Process.Pid)

	go func() {
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			if m.logger != nil {
				m.logger.Info("", 0, "core_stdout", sc.Text())
			}
		}
		_ = pr.Close()
	}()

	go func(c *exec.Cmd, ch chan struct{}) {
		waitErr := c.Wait()
		close(ch)
		m.mu.Lock()
		unexpected := !m.stopping && m.cmd == c
		if m.cmd == c {
			m.cmd = nil
			m.activeSubs = map[string]int{}
			m.auditOK = false
			m.auditPorts = nil
			removePIDFile(m.runtimeDir)
			if unexpected {
				if waitErr != nil {
					m.lastExit = waitErr.Error()
				} else {
					m.lastExit = "内核进程意外退出"
				}
			}
			m.publishRuntimeLocked()
		}
		cb := m.onUnexpected
		m.mu.Unlock()
		if unexpected && cb != nil {
			cb(waitErr)
		}
	}(cmd, done)

	// Wait for controller readiness.
	deadline := time.Now().Add(8 * time.Second)
	for {
		select {
		case <-done:
			return errors.New("Mihomo 内核启动后立即退出")
		case <-ctx.Done():
			m.stopLocked()
			return ctx.Err()
		default:
		}
		if _, _, err := m.apiLocked(ctx, http.MethodGet, "/version", ""); err == nil {
			break
		}
		if time.Now().After(deadline) {
			m.stopLocked()
			return errors.New("等待 Mihomo Controller 就绪超时")
		}
		time.Sleep(60 * time.Millisecond)
	}

	if m.logger != nil {
		m.logger.Info("", m.apiPort, "core_started", fmt.Sprintf("pid=%d", cmd.Process.Pid))
	}
	m.publishRuntimeLocked()
	return nil
}

func (m *Manager) stopLocked() {
	if m.cmd == nil {
		m.publishRuntimeLocked()
		return
	}
	m.stopping = true
	c := m.cmd
	ch := m.done
	m.cmd = nil
	m.activeSubs = map[string]int{}
	m.auditOK = false
	m.auditPorts = nil
	m.publishRuntimeLocked()

	if c.Process != nil {
		_ = c.Process.Signal(os.Interrupt)
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			_ = c.Process.Kill()
			<-ch
		}
	}
	removePIDFile(m.runtimeDir)
}

func (m *Manager) apiLocked(ctx context.Context, method, path, body string) (int, []byte, error) {
	return m.doAPI(ctx, m.apiPort, m.secret, method, path, body)
}

func (m *Manager) doAPI(ctx context.Context, apiPort int, secret, method, path, body string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, fmt.Sprintf("http://127.0.0.1:%d%s", apiPort, path), strings.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err == nil && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		err = fmt.Errorf("%s %s: HTTP %d", method, path, resp.StatusCode)
	}
	return resp.StatusCode, b, err
}

func (m *Manager) runAuditLocked(ctx context.Context, expectedPorts []int) {
	defer m.publishRuntimeLocked()

	if m.cmd == nil || m.cmd.Process == nil {
		m.auditOK = false
		m.auditPorts = nil
		return
	}
	got, err := AuditTCPListeners(ctx, m.cmd.Process.Pid)
	if err != nil {
		m.auditOK = false
		m.auditPorts = nil
		m.auditErr = err.Error()
		return
	}
	want := make([]string, 0, len(expectedPorts))
	for _, p := range expectedPorts {
		want = append(want, fmt.Sprintf("127.0.0.1:%d", p))
	}
	sort.Strings(got)
	sort.Strings(want)
	m.auditPorts = got
	if strings.Join(got, ",") == strings.Join(want, ",") {
		m.auditOK = true
		m.auditErr = ""
	} else {
		m.auditOK = false
		m.auditErr = fmt.Sprintf("监听审计不匹配: 实际=%v 期望=%v", got, want)
		if m.logger != nil {
			m.logger.Error("", 0, "listener_audit_mismatch", m.auditErr)
		}
	}
}

// AuditTCPListeners inspects a running PID's listening TCP sockets via lsof.
func AuditTCPListeners(ctx context.Context, pid int) ([]string, error) {
	tctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(tctx, "lsof", "-nP", "-a", "-p", strconv.Itoa(pid), "-iTCP", "-sTCP:LISTEN", "-Fn").Output()
	if err != nil {
		return nil, fmt.Errorf("lsof 审计失败: %w", err)
	}
	var listeners []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "n") && len(line) > 1 {
			listeners = append(listeners, line[1:])
		}
	}
	sort.Strings(listeners)
	return listeners, nil
}

func checkPortFree(port int) error {
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	return ln.Close()
}

func allocEphemeralPort() (int, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}
