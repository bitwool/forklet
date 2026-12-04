package sub

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFetchSecurityBoundaries(t *testing.T) {
	// 1. Plain HTTP must be rejected immediately.
	if _, err := Fetch(context.Background(), "http://example.com/sub", FetchOptions{}); err == nil {
		t.Fatal("expected HTTP URL to be rejected")
	}

	// In-memory RoundTripper exercises real http.Client redirect and size-limit checks without sockets.
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/downgrade":
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"http://plain.example.com/sub"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		case "/big":
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(strings.Repeat("a", 2048))),
				Request:    r,
			}, nil
		case "/status500":
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Body:       io.NopCloser(strings.NewReader("err")),
				Request:    r,
			}, nil
		default:
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("proxies:\n  - {name: JP-1, type: trojan, server: jp.example.com, port: 443, password: p}\n")),
				Request:    r,
			}, nil
		}
	})

	opts := FetchOptions{Client: &http.Client{Transport: rt}, MaxBytes: 1024}
	if _, err := Fetch(context.Background(), "https://sub.example.com/downgrade", opts); err == nil {
		t.Fatal("expected HTTPS->HTTP redirect downgrade to be blocked")
	}
	if _, err := Fetch(context.Background(), "https://sub.example.com/big", opts); err == nil {
		t.Fatal("expected oversized response to be rejected")
	}
	if _, err := Fetch(context.Background(), "https://sub.example.com/status500", opts); err == nil {
		t.Fatal("expected non-200 response to be rejected")
	}
	body, err := Fetch(context.Background(), "https://sub.example.com/ok", opts)
	if err != nil || !strings.Contains(string(body), "JP-1") {
		t.Fatalf("expected valid HTTPS fetch, got err=%v body=%q", err, string(body))
	}
}

func TestParseAndFilterWhitelistBoundaries(t *testing.T) {
	sample := `
rules:
  - MATCH,DIRECT
proxy-groups:
  - {name: evil, type: select, proxies: [DIRECT]}
proxies:
  - name: JP-Good
    type: vless
    server: jp1.example.com
    port: 443
    uuid: 11111111-1111-1111-1111-111111111111
    tls: true
    servername: jp1.example.com
    udp: true
    x-unknown-evil-field: injected
  - name: DirectNode
    type: DIRECT
    server: 1.1.1.1
    port: 443
  - name: LoopbackNode
    type: trojan
    server: 127.0.0.1
    port: 443
    password: secret
  - name: ChainedNode
    type: trojan
    server: jp2.example.com
    port: 443
    password: secret
    dialer-proxy: other-sub
  - name: UnknownProto
    type: hysteria99
    server: jp3.example.com
    port: 443
  - name: US-Good
    type: ss
    server: us1.example.com
    port: 8388
    cipher: aes-128-gcm
    password: pw
`
	nodes, stats, err := ParseAndFilter([]byte(sample), "^JP-")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if stats.RawCount != 6 || stats.WhitelistDropped != 4 || stats.MatchedCount != 1 || stats.EmptyMatch {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(nodes) != 1 || nodes[0].Name != "JP-Good" {
		t.Fatalf("expected only JP-Good, got %+v", nodes)
	}
	if _, leaked := nodes[0].Fields["x-unknown-evil-field"]; leaked {
		t.Fatal("unknown field must not pass through whitelist")
	}
	if nodes[0].Fields["udp"] != false {
		t.Fatalf("udp must be forced false, got %v", nodes[0].Fields["udp"])
	}

	yamlOut, err := MarshalProviderYAML(nodes)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(yamlOut), "x-unknown-evil-field") || strings.Contains(string(yamlOut), "MATCH,DIRECT") {
		t.Fatalf("unexpected leakage in marshaled provider: %s", yamlOut)
	}

	// Zero match must be a valid empty result (err == nil, EmptyMatch == true).
	emptyNodes, emptyStats, err := ParseAndFilter([]byte(sample), "^NO-SUCH-REGION")
	if err != nil {
		t.Fatalf("zero match should not error: %v", err)
	}
	if len(emptyNodes) != 0 || !emptyStats.EmptyMatch {
		t.Fatalf("expected valid empty match, got len=%d stats=%+v", len(emptyNodes), emptyStats)
	}
}

func TestParseRejectsUnsupportedTransportAndPlugin(t *testing.T) {
	sample := `
proxies:
  - name: BadTransport
    type: vmess
    server: a.example.com
    port: 443
    uuid: 11111111-1111-1111-1111-111111111111
    network: h2
  - name: BadPlugin
    type: ss
    server: b.example.com
    port: 8388
    cipher: aes-128-gcm
    password: pw
    plugin: shadow-tls
  - name: GoodWS
    type: vmess
    server: c.example.com
    port: 443
    uuid: 11111111-1111-1111-1111-111111111111
    network: ws
    ws-opts:
      path: /ws
  - name: GoodObfs
    type: ss
    server: d.example.com
    port: 8388
    cipher: aes-128-gcm
    password: pw
    plugin: obfs
    plugin-opts:
      mode: tls
      host: d.example.com
`
	nodes, stats, err := ParseAndFilter([]byte(sample), "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if stats.RawCount != 4 || stats.WhitelistDropped != 2 || len(nodes) != 2 {
		t.Fatalf("expected 2 dropped and 2 kept, got stats=%+v nodes=%+v", stats, nodes)
	}
	reasons := strings.Join(stats.DroppedReasons, "; ")
	if !strings.Contains(reasons, "不支持的传输方式(h2)") || !strings.Contains(reasons, "不支持的 ss 插件(shadow-tls)") {
		t.Fatalf("expected drop reasons for h2 and shadow-tls, got %v", stats.DroppedReasons)
	}
}

func TestParseDuplicateNodeNamesUseStableEndpointSuffix(t *testing.T) {
	sample := `
proxies:
  - {name: JP, type: trojan, server: jp1.example.com, port: 443, password: p}
  - {name: JP, type: trojan, server: jp2.example.com, port: 8443, password: p}
`
	nodes, _, err := ParseAndFilter([]byte(sample), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes[0].Name != "JP" || nodes[1].Name != "JP#jp2.example.com:8443" {
		t.Fatalf("unexpected deduplicated names: %+v", nodes)
	}
}
