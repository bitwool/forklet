package supervisor

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/bitwool/forklet/internal/core"
	"github.com/bitwool/forklet/internal/logx"
	"github.com/bitwool/forklet/internal/model"
	"github.com/bitwool/forklet/internal/store"
	"github.com/bitwool/forklet/internal/sub"
)

// Options configures the application-layer Supervisor.
type Options struct {
	Paths           store.Paths
	MihomoBin       string
	ExpectedSHA256  string
	HealthURL       string
	HTTPCheckURL    string
	HTTPSCheckURL   string
	TLSConfig       *tls.Config
	FetchOptions    sub.FetchOptions
	ParseOptions    sub.ParseOptions
	ReconcileEvery  time.Duration
	CrashBackoffs   []time.Duration // backoff delays for automatic core recovery; nil uses defaults
	CrashResetAfter time.Duration   // stable uptime after which consecutive crash count resets
}

// Supervisor coordinates subscription storage, fetch/whitelist pipeline, single-process Mihomo core,
// per-URL gate reconciliation, and end-to-end fixed-port connectivity checks.
type Supervisor struct {
	opMu           sync.Mutex // serializes state-mutating and core operations
	mu             sync.RWMutex
	opts           Options
	store          *store.Store
	logger         *logx.Logger
	core           *core.Manager
	states         map[string]*subLiveState
	stopCh         chan struct{}
	stopOnce       sync.Once
	onChangeHook   func()
	crashCount     int
	coreStartedAt  time.Time
	autoRestarting bool
}

type subLiveState struct {
	listenState   model.ListenState
	healthState   model.HealthState
	gatePassing   bool
	selectedNode  string
	nodes         []model.NodeStatus
	lastPortCheck *model.PortCheckResult
	notice        string
}

// New initializes the store, rotating logger, and core manager.
func New(opts Options) (*Supervisor, error) {
	if err := opts.Paths.Ensure(); err != nil {
		return nil, err
	}
	if opts.HealthURL == "" {
		opts.HealthURL = core.DefaultHealthURL
	}
	if opts.HTTPCheckURL == "" {
		opts.HTTPCheckURL = "http://cp.cloudflare.com/generate_204"
	}
	if opts.HTTPSCheckURL == "" {
		opts.HTTPSCheckURL = opts.HealthURL
	}
	if opts.ReconcileEvery <= 0 {
		opts.ReconcileEvery = 60 * time.Second
	}
	if opts.CrashBackoffs == nil {
		opts.CrashBackoffs = []time.Duration{1 * time.Second, 5 * time.Second, 15 * time.Second}
	}
	if opts.CrashResetAfter <= 0 {
		opts.CrashResetAfter = 2 * time.Minute
	}

	st, err := store.Open(opts.Paths.StoreFile)
	if err != nil {
		return nil, err
	}
	logger, err := logx.New(filepath.Join(opts.Paths.LogsDir, "app.log"), logx.DefaultMaxBytes, logx.DefaultMaxFiles)
	if err != nil {
		return nil, err
	}

	sup := &Supervisor{
		opts:   opts,
		store:  st,
		logger: logger,
		states: map[string]*subLiveState{},
		stopCh: make(chan struct{}),
	}
	sup.core = core.NewManager(
		opts.MihomoBin,
		opts.ExpectedSHA256,
		opts.Paths.RuntimeDir,
		opts.HealthURL,
		logger,
		sup.handleCoreUnexpectedExit,
	)

	// Initialize runtime state entries from persisted subscriptions.
	for _, s := range st.List() {
		sup.states[s.ID] = initialLiveState(s)
	}
	return sup, nil
}

// SetOnChange registers a callback invoked whenever state changes (used by Viva UI to trigger repaint).
func (s *Supervisor) SetOnChange(fn func()) {
	s.mu.Lock()
	s.onChangeHook = fn
	s.mu.Unlock()
}

// Start syncs any enabled subscriptions with the core and starts periodic gate reconciliation.
func (s *Supervisor) Start(ctx context.Context) error {
	if err := s.SyncCore(ctx); err != nil {
		s.logger.Error("", 0, "core_start_failed", err.Error())
		return err
	}
	go s.reconcileLoop()
	return nil
}

// Stop stops background loops, terminates the Mihomo child process, and closes log files.
func (s *Supervisor) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
		s.core.Stop()
		_ = s.logger.Close()
	})
}

// Snapshot returns immutable state copies for rendering in the UI.
func (s *Supervisor) Snapshot() (model.CoreRuntime, []model.SubRuntime, []model.LogEntry) {
	coreRT := s.core.Runtime()
	subs := s.store.List()

	s.mu.RLock()
	out := make([]model.SubRuntime, 0, len(subs))
	for _, item := range subs {
		live := s.states[item.ID]
		if live == nil {
			live = initialLiveState(item)
		}
		nodesCopy := append([]model.NodeStatus(nil), live.nodes...)
		var checkCopy *model.PortCheckResult
		if live.lastPortCheck != nil {
			c := *live.lastPortCheck
			checkCopy = &c
		}
		out = append(out, model.SubRuntime{
			Sub:           item,
			ListenState:   live.listenState,
			HealthState:   live.healthState,
			GatePassing:   live.gatePassing,
			SelectedNode:  live.selectedNode,
			Nodes:         nodesCopy,
			LastPortCheck: checkCopy,
			Notice:        live.notice,
		})
	}
	s.mu.RUnlock()

	return coreRT, out, s.logger.Entries()
}

// UpsertSubscription validates and saves a subscription.
// If FilterRegex changed and cached compliant nodes exist, re-filters immediately without re-fetching.
// If URL changed, clears stale runtime state and closes the gate until refreshed.
func (s *Supervisor) UpsertSubscription(ctx context.Context, input model.Subscription) (model.Subscription, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	var prevRegex, prevURL string
	var prevPort int
	var hadPrev bool
	if input.ID != "" {
		if prev, ok := s.store.Get(input.ID); ok {
			prevRegex = prev.FilterRegex
			prevURL = prev.URL
			prevPort = prev.Port
			hadPrev = true
		}
	}

	saved, err := s.store.Upsert(input)
	if err != nil {
		return model.Subscription{}, err
	}

	urlChanged := hadPrev && prevURL != saved.URL
	regexChanged := hadPrev && !urlChanged && prevRegex != saved.FilterRegex
	portChanged := hadPrev && prevPort != saved.Port
	providerUpdated := false

	if urlChanged {
		if err := core.WriteProviderFile(s.providerPath(saved.ID), nil); err != nil {
			return model.Subscription{}, err
		}
		providerUpdated = true
		s.mu.Lock()
		st := s.ensureStateLocked(saved)
		st.nodes = nil
		st.gatePassing = false
		st.selectedNode = ""
		if saved.Enabled {
			st.healthState = model.HealthNoMatch
			st.notice = "订阅地址已变更，已阻断流量，请重新更新订阅。"
		} else {
			st.healthState = model.HealthStopped
			st.notice = ""
		}
		s.mu.Unlock()
		s.logger.Info(saved.ID, saved.Port, "sub_url_changed", "cleared_cached_nodes")
	} else if regexChanged && len(saved.LastCompliantNodes) > 0 {
		// Re-apply FilterRegex immediately against cached compliant nodes when regex changes.
		matched, err := sub.FilterNodes(saved.LastCompliantNodes, saved.FilterRegex)
		if err != nil {
			return model.Subscription{}, err
		}
		saved, err = s.store.ApplyFilteredNodes(saved.ID, matched)
		if err != nil {
			return model.Subscription{}, err
		}
		if err := core.WriteProviderFile(s.providerPath(saved.ID), matched); err != nil {
			return model.Subscription{}, err
		}
		providerUpdated = true
		s.mu.Lock()
		st := s.ensureStateLocked(saved)
		st.nodes = nodesToInitialStatus(matched)
		if len(matched) == 0 {
			st.healthState = model.HealthNoMatch
			st.gatePassing = false
			st.selectedNode = ""
			st.notice = "新正则匹配数为 0，已实时阻断全部流量。"
		} else {
			st.notice = ""
			if saved.Enabled {
				st.healthState = model.HealthTesting
			}
		}
		s.mu.Unlock()
		s.logger.Info(saved.ID, saved.Port, "regex_reapplied", fmt.Sprintf("matched=%d", len(matched)))
	}

	s.mu.Lock()
	if _, ok := s.states[saved.ID]; !ok {
		s.states[saved.ID] = initialLiveState(saved)
	}
	s.mu.Unlock()
	s.logger.Info(saved.ID, saved.Port, "sub_saved", saved.Name)
	if saved.Enabled {
		if portChanged || !s.core.HasActiveSub(saved.ID, saved.Port) {
			_ = s.syncCoreOpLocked(ctx)
		} else if providerUpdated {
			_ = s.reloadSingleProviderOrSyncOpLocked(ctx, saved)
		}
	}
	s.notify()
	return saved, nil
}

// DeleteSubscription removes a subscription, deletes its provider file, and releases its listener.
func (s *Supervisor) DeleteSubscription(ctx context.Context, id string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	subItem, ok := s.store.Get(id)
	if !ok {
		return fmt.Errorf("订阅 %s 不存在", id)
	}
	if err := s.store.Delete(id); err != nil {
		return err
	}
	_ = os.Remove(s.providerPath(id))
	s.mu.Lock()
	delete(s.states, id)
	s.mu.Unlock()
	s.logger.Info(id, subItem.Port, "sub_deleted", subItem.Name)
	if subItem.Enabled {
		_ = s.syncCoreOpLocked(ctx)
	}
	s.notify()
	return nil
}

// SetEnabled toggles a subscription's enabled state without changing its fixed port.
func (s *Supervisor) SetEnabled(ctx context.Context, id string, enabled bool) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	saved, err := s.store.SetEnabled(id, enabled)
	if err != nil {
		return err
	}
	s.logger.Info(id, saved.Port, "sub_toggle", fmt.Sprintf("enabled=%v", enabled))
	if !enabled {
		s.mu.Lock()
		st := s.ensureStateLocked(saved)
		st.listenState = model.ListenStopped
		st.healthState = model.HealthStopped
		st.gatePassing = false
		st.selectedNode = ""
		st.notice = ""
		s.mu.Unlock()
	}
	err = s.syncCoreOpLocked(ctx)
	s.notify()
	return err
}

// RefreshAll refreshes all subscriptions sequentially using incremental single-provider updates.
func (s *Supervisor) RefreshAll(ctx context.Context) (okCount, failCount int) {
	subs := s.store.List()
	for _, item := range subs {
		if ctx.Err() != nil {
			break
		}
		if err := s.RefreshSubscription(ctx, item.ID); err != nil {
			failCount++
		} else {
			okCount++
		}
	}
	return okCount, failCount
}

// RefreshSubscription fetches over HTTPS, reconstructs nodes via whitelist, applies regex,
// preserves last-valid config on failure, or applies valid empty match immediately.
func (s *Supervisor) RefreshSubscription(ctx context.Context, id string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	subItem, ok := s.store.Get(id)
	if !ok {
		return fmt.Errorf("订阅 %s 不存在", id)
	}
	now := time.Now()
	body, err := sub.Fetch(ctx, subItem.URL, s.opts.FetchOptions)
	if err != nil {
		return s.handleFetchFailure(subItem, err, now)
	}
	compliant, stats, err := sub.ParseCompliantWithOptions(body, s.opts.ParseOptions)
	if err != nil {
		return s.handleFetchFailure(subItem, err, now)
	}
	nodes, err := sub.FilterNodes(compliant, subItem.FilterRegex)
	if err != nil {
		return s.handleFetchFailure(subItem, err, now)
	}
	stats.MatchedCount = len(nodes)
	stats.EmptyMatch = len(nodes) == 0

	updated, err := s.store.RecordFetchSuccess(id, compliant, nodes, stats, now)
	if err != nil {
		return err
	}
	if err := core.WriteProviderFile(s.providerPath(id), nodes); err != nil {
		return err
	}

	s.logger.Info(id, updated.Port, "sub_refreshed",
		fmt.Sprintf("raw=%d dropped=%d matched=%d", stats.RawCount, stats.WhitelistDropped, stats.MatchedCount))

	s.mu.Lock()
	st := s.ensureStateLocked(updated)
	st.nodes = nodesToInitialStatus(nodes)
	if stats.EmptyMatch {
		st.healthState = model.HealthNoMatch
		st.gatePassing = false
		st.selectedNode = ""
		st.notice = "解析成功但正则匹配数为 0，已阻断全部流量且不沿用旧节点。"
	} else {
		st.notice = ""
		if updated.Enabled {
			st.healthState = model.HealthTesting
		}
	}
	s.mu.Unlock()

	if updated.Enabled {
		_ = s.reloadSingleProviderOrSyncOpLocked(ctx, updated)
	}
	s.notify()
	return nil
}

func (s *Supervisor) handleFetchFailure(subItem model.Subscription, fetchErr error, now time.Time) error {
	updated, storeErr := s.store.RecordFetchFailure(subItem.ID, fetchErr.Error(), now)
	s.logger.Error(subItem.ID, subItem.Port, "sub_fetch_failed", fetchErr.Error())
	if storeErr != nil {
		return fetchErr
	}

	s.mu.Lock()
	st := s.ensureStateLocked(updated)
	if len(updated.LastValidNodes) > 0 && (!updated.Enabled || st.gatePassing) {
		st.healthState = model.HealthStaleFallback
		st.notice = fmt.Sprintf("更新失败（%s），当前仍沿用 %s 的旧配置。",
			fetchErr.Error(), updated.LastValidAt.Format("01-02 15:04"))
	} else if len(updated.LastValidNodes) > 0 {
		st.healthState = model.HealthAllFailed
		st.notice = fmt.Sprintf("更新失败（%s），保留 %s 的旧配置（当前端口仍阻断）。",
			fetchErr.Error(), updated.LastValidAt.Format("01-02 15:04"))
	} else {
		st.healthState = model.HealthAllFailed
		st.gatePassing = false
		st.notice = fmt.Sprintf("首次更新失败（%s），暂无可用旧配置。", fetchErr.Error())
	}
	s.mu.Unlock()
	s.notify()
	return fetchErr
}

// SyncCore writes provider files for all enabled subscriptions, applies Mihomo config,
// marks any externally conflicted ports, and triggers gate reconciliation.
func (s *Supervisor) SyncCore(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	return s.syncCoreOpLocked(ctx)
}

func (s *Supervisor) reloadSingleProviderOrSyncOpLocked(ctx context.Context, item model.Subscription) error {
	if s.core.HasActiveSub(item.ID, item.Port) {
		if err := s.core.UpdateProvider(ctx, item.ID); err == nil {
			return s.reconcileSubscriptionOpLocked(ctx, item.ID, true)
		}
		s.logger.Warn(item.ID, item.Port, "provider_reload_fallback", "fallback_to_full_sync")
	}
	return s.syncCoreOpLocked(ctx)
}

func (s *Supervisor) syncCoreOpLocked(ctx context.Context) error {
	subs := s.store.List()
	desired := make([]core.RenderSubscription, 0, len(subs))
	for _, item := range subs {
		if !item.Enabled {
			continue
		}
		provPath := s.providerPath(item.ID)
		if err := core.WriteProviderFile(provPath, item.LastValidNodes); err != nil {
			return err
		}
		desired = append(desired, core.RenderSubscription{
			ID:           item.ID,
			Port:         item.Port,
			ProviderPath: provPath,
		})
	}

	if len(desired) == 0 {
		s.core.Stop()
		s.notify()
		return nil
	}

	conflicts, err := s.core.Apply(ctx, desired)
	s.mu.Lock()
	if err == nil && s.coreStartedAt.IsZero() {
		s.coreStartedAt = time.Now()
	}
	for _, item := range subs {
		st := s.ensureStateLocked(item)
		if !item.Enabled {
			st.listenState = model.ListenStopped
			st.healthState = model.HealthStopped
			st.gatePassing = false
			continue
		}
		if msg, conflicted := conflicts[item.ID]; conflicted {
			st.listenState = model.ListenConflict
			st.healthState = model.HealthConflict
			st.gatePassing = false
			st.notice = msg + "，Forklet 不会自动更换端口。"
			continue
		}
		if err != nil {
			st.listenState = model.ListenCoreExited
			st.healthState = model.HealthCoreExited
			st.gatePassing = false
			st.notice = "内核启动失败：" + err.Error()
			continue
		}
		st.listenState = model.ListenListening
		if len(item.LastValidNodes) == 0 {
			st.healthState = model.HealthNoMatch
			st.gatePassing = false
		} else if st.healthState != model.HealthAvailable && st.healthState != model.HealthStaleFallback {
			st.healthState = model.HealthTesting
		}
	}
	s.mu.Unlock()
	s.notify()

	if err != nil {
		return err
	}

	for _, d := range desired {
		if _, conflicted := conflicts[d.ID]; conflicted {
			continue
		}
		subCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_ = s.reconcileSubscriptionOpLocked(subCtx, d.ID, true)
		cancel()
	}
	return nil
}

// SelectNode pins a subscription to a specific node in its own provider (empty nodeName restores auto url-test).
func (s *Supervisor) SelectNode(ctx context.Context, id, nodeName string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	saved, err := s.store.SetManualNode(id, nodeName)
	if err != nil {
		return err
	}
	if nodeName == "" {
		s.logger.Info(id, saved.Port, "node_select_auto", "restored_auto_url_test")
	} else {
		s.logger.Info(id, saved.Port, "node_select_manual", nodeName)
	}
	if saved.Enabled {
		if err := s.reconcileSubscriptionOpLocked(ctx, id, true); err != nil {
			s.notify()
			return err
		}
	}
	s.notify()
	return nil
}

// ReconcileSubscription probes a subscription's provider, evaluates per-URL health,
// and switches its Mihomo gate to manual node / auto-<id> (when healthy) or REJECT (when unhealthy/empty).
func (s *Supervisor) ReconcileSubscription(ctx context.Context, id string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	return s.reconcileSubscriptionOpLocked(ctx, id, true)
}

func (s *Supervisor) reconcilePassive(ctx context.Context, id string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	return s.reconcileSubscriptionOpLocked(ctx, id, false)
}

func (s *Supervisor) reconcileSubscriptionOpLocked(ctx context.Context, id string, forceProbe bool) error {
	subItem, ok := s.store.Get(id)
	if !ok || !subItem.Enabled {
		return nil
	}

	if len(subItem.LastValidNodes) == 0 {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.core.SetGate(closeCtx, id, false)
		cancel()
		s.mu.Lock()
		st := s.ensureStateLocked(subItem)
		st.healthState = model.HealthNoMatch
		st.gatePassing = false
		st.selectedNode = ""
		st.nodes = nil
		s.mu.Unlock()
		s.notify()
		return nil
	}

	nodes, anyHealthy, autoSelected, err := s.core.InspectProvider(ctx, id, forceProbe)
	if err != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		closeErr := s.core.SetGate(closeCtx, id, false)
		cancel()
		if closeErr != nil {
			s.logger.Error(id, subItem.Port, "gate_close_failed", closeErr.Error())
		}
		s.mu.Lock()
		st := s.ensureStateLocked(subItem)
		st.gatePassing = false
		st.selectedNode = ""
		st.healthState = model.HealthAllFailed
		if closeErr != nil {
			st.notice = "节点健康探测失败且关闭闸门异常，请检查或重启内核。"
		} else {
			st.notice = "节点健康探测失败或超时，已自动阻断该端口流量。"
		}
		s.mu.Unlock()
		s.notify()
		return err
	}

	// Merge static metadata (protocol/server/port) into runtime node statuses.
	metaByName := map[string]model.Node{}
	for _, n := range subItem.LastValidNodes {
		metaByName[n.Name] = n
	}

	manual := subItem.ManualNode
	gateTarget := "REJECT"
	gateOpen := false
	activeNode := ""
	manualFailedNotice := ""

	if manual != "" {
		foundManual := false
		for i := range nodes {
			if meta, ok := metaByName[nodes[i].Name]; ok {
				nodes[i].Type = meta.Type
				nodes[i].Server = meta.Server
				nodes[i].Port = meta.Port
			}
			if nodes[i].Name == manual {
				foundManual = true
				if nodes[i].Healthy {
					gateTarget = manual
					gateOpen = true
					activeNode = manual
					nodes[i].Selected = true
				} else {
					nodes[i].Selected = false
					manualFailedNotice = fmt.Sprintf("手动选择的节点 %q 探测失败，已自动阻断流量，请切换其他节点或恢复自动选点。", manual)
				}
			} else {
				nodes[i].Selected = false
			}
		}
		if !foundManual {
			manualFailedNotice = fmt.Sprintf("手动选择的节点 %q 已不存在于当前订阅，已自动阻断流量，请重新选择或恢复自动选点。", manual)
		}
	} else {
		for i := range nodes {
			if meta, ok := metaByName[nodes[i].Name]; ok {
				nodes[i].Type = meta.Type
				nodes[i].Server = meta.Server
				nodes[i].Port = meta.Port
			}
		}
		if anyHealthy {
			gateTarget = core.AutoName(id)
			gateOpen = true
			activeNode = autoSelected
		}
	}

	gateCtx := ctx
	var gateCancel context.CancelFunc
	if !gateOpen {
		gateCtx, gateCancel = context.WithTimeout(context.Background(), 2*time.Second)
		defer gateCancel()
	}
	if err := s.core.SetGateTarget(gateCtx, id, gateTarget); err != nil {
		s.logger.Error(id, subItem.Port, "gate_set_failed", err.Error())
		return err
	}

	s.mu.Lock()
	st := s.ensureStateLocked(subItem)
	st.nodes = nodes
	st.gatePassing = gateOpen
	if gateOpen {
		st.selectedNode = activeNode
		if subItem.LastFetchErr != "" {
			st.healthState = model.HealthStaleFallback
		} else {
			st.healthState = model.HealthAvailable
			st.notice = ""
		}
	} else {
		st.selectedNode = ""
		st.healthState = model.HealthAllFailed
		if manualFailedNotice != "" {
			st.notice = manualFailedNotice
		} else {
			st.notice = "全部候选节点探测失败，已自动阻断该端口流量。"
		}
	}
	s.mu.Unlock()

	s.logger.Info(id, subItem.Port, "gate_reconciled",
		fmt.Sprintf("open=%v target=%s selected=%s nodes=%d", gateOpen, gateTarget, activeNode, len(nodes)))
	s.notify()
	return nil
}

// CheckPort performs a real end-to-end connectivity test through 127.0.0.1:<port>
// across HTTP proxy, HTTPS CONNECT, and SOCKS5 TCP concurrently.
func (s *Supervisor) CheckPort(ctx context.Context, id string) (model.PortCheckResult, error) {
	subItem, ok := s.store.Get(id)
	if !ok {
		return model.PortCheckResult{}, fmt.Errorf("订阅 %s 不存在", id)
	}
	res := model.PortCheckResult{CheckedAt: time.Now()}

	s.mu.RLock()
	st := s.states[id]
	listening := st != nil && st.listenState == model.ListenListening
	s.mu.RUnlock()

	if !listening {
		res.OK = false
		res.Summary = "端口未监听，无法检测"
		s.savePortCheck(id, res)
		return res, nil
	}

	var (
		httpMs, connMs, s5Ms    int
		httpErr, connErr, s5Err error
		wg                      sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		httpMs, httpErr = s.probeThroughPort(ctx, "http", subItem.Port, s.opts.HTTPCheckURL)
	}()
	go func() {
		defer wg.Done()
		connMs, connErr = s.probeThroughPort(ctx, "http", subItem.Port, s.opts.HTTPSCheckURL)
	}()
	go func() {
		defer wg.Done()
		s5Ms, s5Err = s.probeThroughPort(ctx, "socks5", subItem.Port, s.opts.HTTPSCheckURL)
	}()
	wg.Wait()

	res.HTTPMs = httpMs
	res.ConnectMs = connMs
	res.SOCKS5Ms = s5Ms

	if httpErr == nil && connErr == nil && s5Err == nil {
		res.OK = true
		res.Summary = "HTTP / CONNECT / SOCKS5 全部通过"
	} else {
		res.OK = false
		res.Summary = "端口拒绝或连接失败（无直连回退）"
		for _, e := range []error{httpErr, connErr, s5Err} {
			if e != nil {
				res.Error = e.Error()
				break
			}
		}
	}

	s.savePortCheck(id, res)
	s.logger.Info(id, subItem.Port, "port_e2e_check",
		fmt.Sprintf("ok=%v http=%dms connect=%dms socks5=%dms", res.OK, res.HTTPMs, res.ConnectMs, res.SOCKS5Ms))
	s.notify()
	return res, nil
}

// RestartCore cleanly restarts the managed Mihomo core and re-reconciles all enabled subscriptions.
func (s *Supervisor) RestartCore(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	s.mu.Lock()
	s.crashCount = 0
	s.coreStartedAt = time.Time{}
	s.autoRestarting = false
	s.mu.Unlock()

	s.core.Stop()
	return s.syncCoreOpLocked(ctx)
}

func (s *Supervisor) probeThroughPort(ctx context.Context, scheme string, port int, target string) (int, error) {
	tr := &http.Transport{
		Proxy:             http.ProxyURL(&url.URL{Scheme: scheme, Host: fmt.Sprintf("127.0.0.1:%d", port)}),
		TLSClientConfig:   s.opts.TLSConfig,
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return int(time.Since(start).Milliseconds()), nil
}

func (s *Supervisor) handleCoreUnexpectedExit(err error) {
	msg := "内核意外退出"
	if err != nil {
		msg = fmt.Sprintf("内核意外退出: %v", err)
	}
	s.logger.Error("", 0, "core_unexpected_exit", msg)

	var (
		shouldRestart bool
		delay         time.Duration
		attempt       int
		maxAttempts   = len(s.opts.CrashBackoffs)
	)

	s.mu.Lock()
	if !s.coreStartedAt.IsZero() && time.Since(s.coreStartedAt) >= s.opts.CrashResetAfter {
		s.crashCount = 0
	}
	s.coreStartedAt = time.Time{}

	notice := "Mihomo 内核意外退出，端口已停止服务，未启用替代出口。"
	if maxAttempts > 0 && !s.autoRestarting {
		if s.crashCount < maxAttempts {
			delay = s.opts.CrashBackoffs[s.crashCount]
			s.crashCount++
			attempt = s.crashCount
			s.autoRestarting = true
			shouldRestart = true
			notice = fmt.Sprintf("Mihomo 内核意外退出，端口已阻断，%s 后将自动尝试第 %d/%d 次重启。",
				delay.Round(time.Second), attempt, maxAttempts)
		} else {
			notice = fmt.Sprintf("Mihomo 内核连续 %d 次意外退出，已停止自动重启，请排查日志后手动重启内核。", maxAttempts)
		}
	}

	for _, st := range s.states {
		if st.listenState != model.ListenStopped {
			st.listenState = model.ListenCoreExited
			st.healthState = model.HealthCoreExited
			st.gatePassing = false
			st.selectedNode = ""
			st.notice = notice
		}
	}
	s.mu.Unlock()
	s.notify()

	if shouldRestart {
		go s.scheduleAutoRestart(delay, attempt, maxAttempts)
	}
}

func (s *Supervisor) scheduleAutoRestart(delay time.Duration, attempt, maxAttempts int) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-s.stopCh:
		return
	case <-timer.C:
	}

	s.logger.Warn("", 0, "core_auto_restart", fmt.Sprintf("attempt=%d/%d", attempt, maxAttempts))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	err := s.SyncCore(ctx)
	cancel()

	s.mu.Lock()
	s.autoRestarting = false
	s.mu.Unlock()

	if err != nil {
		s.logger.Error("", 0, "core_auto_restart_failed", fmt.Sprintf("attempt=%d/%d err=%v", attempt, maxAttempts, err))
	} else {
		s.logger.Info("", 0, "core_auto_restart_ok", fmt.Sprintf("attempt=%d/%d", attempt, maxAttempts))
	}
}

func (s *Supervisor) reconcileLoop() {
	ticker := time.NewTicker(s.opts.ReconcileEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			// If any previously conflicted port has been released by external processes, re-sync automatically.
			if s.hasResolvedPortConflict() {
				syncCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				_ = s.SyncCore(syncCtx)
				cancel()
				continue
			}
			if !s.core.Runtime().Running {
				continue
			}
			for _, item := range s.store.List() {
				select {
				case <-s.stopCh:
					return
				default:
				}
				if !item.Enabled {
					continue
				}
				subCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				_ = s.reconcilePassive(subCtx, item.ID)
				cancel()
			}
		}
	}
}

func (s *Supervisor) hasResolvedPortConflict() bool {
	subs := s.store.List()
	var conflictedPorts []int
	s.mu.RLock()
	for _, item := range subs {
		if !item.Enabled {
			continue
		}
		if st := s.states[item.ID]; st != nil && st.listenState == model.ListenConflict {
			conflictedPorts = append(conflictedPorts, item.Port)
		}
	}
	s.mu.RUnlock()

	for _, port := range conflictedPorts {
		ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			_ = ln.Close()
			return true
		}
	}
	return false
}

func (s *Supervisor) savePortCheck(id string, res model.PortCheckResult) {
	s.mu.Lock()
	if st, ok := s.states[id]; ok {
		c := res
		st.lastPortCheck = &c
	}
	s.mu.Unlock()
}

func (s *Supervisor) providerPath(id string) string {
	return filepath.Join(s.opts.Paths.ProvidersDir, "provider-"+id+".yaml")
}

func (s *Supervisor) ensureStateLocked(item model.Subscription) *subLiveState {
	st, ok := s.states[item.ID]
	if !ok {
		st = initialLiveState(item)
		s.states[item.ID] = st
	}
	return st
}

func (s *Supervisor) notify() {
	s.mu.RLock()
	fn := s.onChangeHook
	s.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

func initialLiveState(item model.Subscription) *subLiveState {
	st := &subLiveState{
		listenState: model.ListenStopped,
		healthState: model.HealthStopped,
		nodes:       nodesToInitialStatus(item.LastValidNodes),
	}
	if item.Enabled {
		st.listenState = model.ListenStarting
		st.healthState = model.HealthTesting
	}
	return st
}

func nodesToInitialStatus(nodes []model.Node) []model.NodeStatus {
	out := make([]model.NodeStatus, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, model.NodeStatus{
			Name:   n.Name,
			Type:   n.Type,
			Server: n.Server,
			Port:   n.Port,
			Reason: "等待探测",
		})
	}
	return out
}
