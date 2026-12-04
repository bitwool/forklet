package m1

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/bitwool/forklet/tools/m1/fixture"
)

//go:embed config/core.yaml.tmpl
var coreTemplate embed.FS

type settings struct {
	A, B, API int
	Health    string
	Secret    string
	FilterA   string
}

type core struct {
	settings
	t      *testing.T
	client *http.Client
}

func addr(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

// start renders the pinned template, writes the two provider files, launches one
// mihomo process and waits for its controller. It then audits the process's real
// TCP listeners with lsof, so a declared loopback-only config cannot hide an
// extra or wildcard socket.
func start(t *testing.T, bin string, l *fixture.Lab, filter string) *core {
	t.Helper()
	dir := t.TempDir()

	// Hold all three allocations concurrently so the OS cannot hand us duplicates.
	var holds []net.Listener
	for range 3 {
		ln, err := net.Listen("tcp4", addr(0))
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		holds = append(holds, ln)
	}
	port := func(i int) int { return holds[i].Addr().(*net.TCPAddr).Port }

	var key [24]byte
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal(err)
	}
	c := &core{
		settings: settings{
			A:       port(0),
			B:       port(1),
			API:     port(2),
			Health:  l.HTTPURL + "/health",
			Secret:  hex.EncodeToString(key[:]),
			FilterA: filter,
		},
		t:      t,
		client: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 4 * time.Second},
	}

	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for side, endpoint := range map[string]string{"a": l.A.Addr, "b": l.B.Addr} {
		_, portStr, err := net.SplitHostPort(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		write(side+".yaml", fmt.Sprintf("proxies:\n  - {name: shared, type: http, server: 127.0.0.1, port: %s}\n", portStr))
	}
	tmpl := template.Must(template.ParseFS(coreTemplate, "config/core.yaml.tmpl"))
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, c.settings); err != nil {
		t.Fatal(err)
	}
	write("config.yaml", buf.String())
	for _, ln := range holds {
		ln.Close()
	}

	cmd := exec.Command(bin, "-d", dir, "-f", filepath.Join(dir, "config.yaml"))
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + dir}
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = cmd.Process.Signal(os.Interrupt)
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
		if t.Failed() {
			t.Log(logs.String())
		}
		for _, p := range []int{c.A, c.B, c.API} {
			ln, err := net.Listen("tcp4", addr(p))
			if err != nil {
				t.Errorf("port %d not released: %v", p, err)
			} else {
				ln.Close()
			}
		}
	})
	deadline := time.Now().Add(8 * time.Second)
	for {
		select {
		case <-done:
			t.Fatal("core exited: " + logs.String())
		default:
		}
		if _, _, err := c.api("GET", "/version", ""); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("controller not ready: " + logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Inspect the running process, not just the declared config.
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "lsof", "-nP", "-a", "-p", strconv.Itoa(cmd.Process.Pid), "-iTCP", "-sTCP:LISTEN", "-Fn").Output()
	if err != nil {
		t.Fatalf("lsof: %v", err)
	}
	var got []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "n") {
			got = append(got, line[1:])
		}
	}
	want := []string{addr(c.A), addr(c.B), addr(c.API)}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("TCP listeners = %q, want %q", got, want)
	}
	return c
}

func (c *core) api(method, path, body string) (int, []byte, error) {
	req, err := http.NewRequest(method, "http://"+addr(c.API)+path, strings.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err == nil && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		err = fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, b)
	}
	return resp.StatusCode, b, err
}

func (c *core) must(method, path, body string) []byte {
	c.t.Helper()
	_, b, err := c.api(method, path, body)
	if err != nil {
		c.t.Fatal(err)
	}
	return b
}

func (c *core) gate(side, target string) {
	c.must("PUT", "/proxies/gate-"+side, fmt.Sprintf(`{"name":%q}`, target))
}

type delayHistory struct {
	Delay int
}

type proxyState struct {
	Name  string
	Alive bool
	// History is the global delay history: adapter/proxy.go URLTest keeps
	// recording successful delays here even when expected-status rejects the
	// response, so it is NOT a per-URL health signal.
	History []delayHistory
	// Extra maps the exact test URL to that URL's own history; a probe that
	// misses its expected status records delay=0 there. This is the only
	// per-URL health signal the controller exposes.
	Extra map[string]struct {
		History []delayHistory
	}
}

type providerState struct {
	Proxies []proxyState
}

type groupState struct {
	All []string
}

// One synchronous observation reconciles a gate. A desktop supervisor must
// repeat this on updates and health events; the core's url-test alone is not a gate.
func (c *core) reconcile(side string, expect bool) bool {
	c.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.t.Logf("healthcheck provider-%s", side)
		if status, body, err := c.api("GET", "/providers/proxies/provider-"+side+"/healthcheck", ""); err != nil {
			c.t.Logf("healthcheck api: %d %s %v", status, body, err)
		}
		var provider providerState
		if err := json.Unmarshal(c.must("GET", "/providers/proxies/provider-"+side, ""), &provider); err != nil {
			c.t.Fatal(err)
		}
		var group groupState
		if err := json.Unmarshal(c.must("GET", "/proxies/auto-"+side, ""), &group); err != nil {
			c.t.Fatal(err)
		}
		eligible := false
		for _, p := range provider.Proxies {
			perURL := -1 // no probe yet: treat as not eligible
			if state, ok := p.Extra[c.Health]; ok && len(state.History) > 0 {
				perURL = state.History[len(state.History)-1].Delay
			}
			c.t.Logf("provider-%s node %q alive=%v globalHistory=%v perURL[%s]=%d inGroup=%v",
				side, p.Name, p.Alive, p.History, c.Health, perURL, contains(group.All, p.Name))
			if contains(group.All, p.Name) && perURL > 0 {
				eligible = true
			}
		}
		if eligible == expect {
			target := "REJECT"
			if eligible {
				target = "auto-" + side
			}
			c.gate(side, target)
			return eligible
		}
		if time.Now().After(deadline) {
			c.gate(side, "REJECT")
			return eligible
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func request(l *fixture.Lab, scheme string, port int, target string) (string, error) {
	tr := &http.Transport{TLSClientConfig: l.TLSConfig(), DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	if port != 0 {
		tr.Proxy = http.ProxyURL(&url.URL{Scheme: scheme, Host: addr(port)})
	}
	resp, err := (&http.Client{Transport: tr, Timeout: 4 * time.Second}).Get(target)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if err == nil && resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return string(b), err
}

// check exercises one port through four entry shapes: plain HTTP, tunnelled
// CONNECT, SOCKS5 to the plain target and SOCKS5 to the TLS target. want==""
// means every attempt must fail without a single target hit.
func check(t *testing.T, l *fixture.Lab, port int, want string) {
	t.Helper()
	for _, r := range []struct{ scheme, target string }{
		{"http", l.HTTPURL},
		{"http", l.HTTPSURL},
		{"socks5", l.HTTPURL},
		{"socks5", l.HTTPSURL},
	} {
		before := l.Counts()
		got, err := request(l, r.scheme, port, r.target)
		if want == "" {
			if err == nil || l.Counts() != before {
				t.Fatalf("port %d %s %s: expected blocked, got %q err=%v, hits %v -> %v",
					port, r.scheme, r.target, got, err, before, l.Counts())
			}
		} else if err != nil || got != want {
			t.Fatalf("port %d %s %s: got %q err=%v, want %q", port, r.scheme, r.target, got, err, want)
		}
	}
}

func TestMihomo(t *testing.T) {
	bin := os.Getenv("MIHOMO_BIN")
	if bin == "" {
		t.Skip("set MIHOMO_BIN to run the pinned-core integration test")
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	v, err := exec.CommandContext(ctx, bin, "-v").CombinedOutput()
	if err != nil || !regexp.MustCompile(`(?i)\bmihomo(?: meta)? v?1\.19\.34\b`).Match(v) {
		t.Fatalf("expected Mihomo v1.19.34, got %q: %v", v, err)
	}
	t.Logf("core: %s", strings.TrimSpace(string(v)))

	t.Run("isolation-and-failure", func(t *testing.T) {
		l := fixture.New(t)
		c := start(t, bin, l, "^shared$")

		check(t, l, 0, "DIRECT")
		check(t, l, c.A, "")
		if !c.reconcile("a", true) || !c.reconcile("b", true) {
			t.Fatal("both providers should be healthy")
		}
		check(t, l, c.A, "A")
		check(t, l, c.B, "B")
		t.Log("same-name nodes: HTTP / CONNECT / SOCKS5 -> A and B")

		l.A.SetHealthy(false)
		if c.reconcile("a", false) {
			t.Fatal("A 503 health check still passed")
		}
		check(t, l, c.A, "")
		check(t, l, c.B, "B")
		c.gate("a", "auto-a")
		check(t, l, c.A, "A")
		t.Log("FINDING: url-test keeps using the first candidate even when every probe missed its expected status; the core does not fail-close on failed probes")
		c.gate("a", "shared")
		check(t, l, c.A, "A")
		t.Log("control: the node's data path is alive while its probe fails, so blocking is a gate decision, not a broken path")
		c.gate("a", "REJECT")
		check(t, l, c.A, "")
		t.Log("the supervisor's gate rejects on probe failure; B unaffected")
		l.A.SetHealthy(true)
		if !c.reconcile("a", true) {
			t.Fatal("A did not recover")
		}
		check(t, l, c.A, "A")
		l.A.Close()
		check(t, l, c.A, "")
		if c.reconcile("a", false) {
			t.Fatal("disconnected A reported healthy")
		}
		check(t, l, c.A, "")
		check(t, l, c.B, "B")
		check(t, l, 0, "DIRECT")
		t.Log("A disconnected: no target hits via A; B and the direct control still work")
	})

	t.Run("zero-matches", func(t *testing.T) {
		l := fixture.New(t)
		c := start(t, bin, l, "^missing$")
		if c.reconcile("a", false) || !c.reconcile("b", true) {
			t.Fatal("expected only B healthy and eligible")
		}
		check(t, l, c.A, "")
		c.gate("a", "auto-a")
		check(t, l, c.A, "")
		check(t, l, c.B, "B")
		check(t, l, 0, "DIRECT")
		t.Log("zero matching candidates: the explicit empty-fallback REJECT blocks all four entry shapes")
	})
}
