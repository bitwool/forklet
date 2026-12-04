package sub

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/bitwool/forklet/internal/model"
)

type rawDoc struct {
	Proxies []map[string]any `yaml:"proxies"`
}

// ParseOptions controls optional parser behavior (AllowLoopback is strictly for local test fixtures).
type ParseOptions struct {
	AllowLoopback bool
}

// ParseAndFilter extracts only directly declared remote nodes from Clash YAML,
// reconstructs each node using a strict per-protocol field whitelist, and applies filterRegex.
func ParseAndFilter(raw []byte, filterRegex string) ([]model.Node, model.PipelineStats, error) {
	return ParseAndFilterWithOptions(raw, filterRegex, ParseOptions{})
}

// ParseAndFilterWithOptions is the parameterized form of ParseAndFilter.
func ParseAndFilterWithOptions(raw []byte, filterRegex string, opts ParseOptions) ([]model.Node, model.PipelineStats, error) {
	var re *regexp.Regexp
	if filterRegex != "" {
		var err error
		re, err = regexp.Compile(filterRegex)
		if err != nil {
			return nil, model.PipelineStats{}, fmt.Errorf("过滤正则无效: %w", err)
		}
	}

	var doc rawDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, model.PipelineStats{}, fmt.Errorf("订阅 YAML 解析失败: %w", err)
	}
	if doc.Proxies == nil {
		return nil, model.PipelineStats{}, errors.New("订阅内容缺少 proxies 节点列表（请使用 Clash YAML 格式订阅链接）")
	}

	stats := model.PipelineStats{
		RawCount: len(doc.Proxies),
	}
	reasonCounts := map[string]int{}
	addDrop := func(reason string) {
		stats.WhitelistDropped++
		reasonCounts[reason]++
	}

	var compliant []model.Node
	usedNames := map[string]int{}

	for _, entry := range doc.Proxies {
		node, reason := sanitizeNode(entry, opts)
		if reason != "" {
			addDrop(reason)
			continue
		}
		// Ensure unique names within a single subscription provider using stable endpoint suffixes
		// so reordering nodes in upstream subscriptions does not drift manual node pins.
		if usedNames[node.Name] > 0 {
			base := fmt.Sprintf("%s#%s:%d", node.Name, node.Server, node.Port)
			candidate := base
			for idx := 2; usedNames[candidate] > 0; idx++ {
				candidate = fmt.Sprintf("%s#%d", base, idx)
			}
			node.Name = candidate
			node.Fields["name"] = node.Name
		}
		usedNames[node.Name]++
		compliant = append(compliant, node)
	}

	var matched []model.Node
	for _, n := range compliant {
		if re == nil || re.MatchString(n.Name) {
			matched = append(matched, n)
		}
	}
	if matched == nil {
		matched = []model.Node{}
	}

	stats.MatchedCount = len(matched)
	stats.EmptyMatch = len(matched) == 0
	if len(reasonCounts) > 0 {
		keys := make([]string, 0, len(reasonCounts))
		for k := range reasonCounts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			stats.DroppedReasons = append(stats.DroppedReasons, fmt.Sprintf("%s ×%d", k, reasonCounts[k]))
		}
	}

	return matched, stats, nil
}

// ParseCompliantWithOptions parses and whitelist-reconstructs all compliant nodes before regex filtering.
func ParseCompliantWithOptions(raw []byte, opts ParseOptions) ([]model.Node, model.PipelineStats, error) {
	return ParseAndFilterWithOptions(raw, "", opts)
}

// FilterNodes applies filterRegex to an already-sanitized list of compliant nodes.
func FilterNodes(compliant []model.Node, filterRegex string) ([]model.Node, error) {
	var re *regexp.Regexp
	if filterRegex != "" {
		var err error
		re, err = regexp.Compile(filterRegex)
		if err != nil {
			return nil, fmt.Errorf("过滤正则无效: %w", err)
		}
	}
	matched := make([]model.Node, 0, len(compliant))
	for _, n := range compliant {
		if re == nil || re.MatchString(n.Name) {
			matched = append(matched, n)
		}
	}
	return matched, nil
}

// MarshalProviderYAML encodes sanitized nodes into a Mihomo file provider YAML document.
func MarshalProviderYAML(nodes []model.Node) ([]byte, error) {
	proxies := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		m := make(map[string]any, len(n.Fields)+1)
		for k, v := range n.Fields {
			m[k] = v
		}
		m["name"] = n.Name
		m["type"] = n.Type
		m["server"] = n.Server
		m["port"] = n.Port
		m["udp"] = false
		proxies = append(proxies, m)
	}
	return yaml.Marshal(map[string]any{"proxies": proxies})
}

var forbiddenChainKeys = []string{"dialer-proxy", "interface-name", "routing-mark"}

func sanitizeNode(raw map[string]any, opts ParseOptions) (model.Node, string) {
	if len(raw) == 0 {
		return model.Node{}, "空节点记录"
	}
	for _, k := range forbiddenChainKeys {
		if v, ok := raw[k]; ok && v != nil && fmt.Sprint(v) != "" {
			return model.Node{}, "含链引用/路由字段(" + k + ")"
		}
	}

	name, ok := asNonEmptyString(raw["name"])
	if !ok {
		return model.Node{}, "缺少节点名称"
	}
	protoRaw, ok := asNonEmptyString(raw["type"])
	if !ok {
		return model.Node{}, "缺少协议类型"
	}
	proto := strings.ToLower(protoRaw)
	switch proto {
	case "direct", "reject", "reject-drop", "pass", "compatible":
		return model.Node{}, "禁止的非远程类型(" + proto + ")"
	case "ss", "trojan", "vless", "vmess", "http", "socks5":
	default:
		return model.Node{}, "未知协议(" + proto + ")"
	}

	server, ok := asNonEmptyString(raw["server"])
	if !ok {
		return model.Node{}, "缺少远程地址"
	}
	if !opts.AllowLoopback && isLoopbackOrUnspecified(server) {
		return model.Node{}, "禁止回环或未指定地址"
	}

	port, ok := asPort(raw["port"])
	if !ok {
		return model.Node{}, "端口越界或无效"
	}

	fields := map[string]any{
		"name":   name,
		"type":   proto,
		"server": server,
		"port":   port,
		"udp":    false,
	}

	switch proto {
	case "ss":
		cipher, ok := asNonEmptyString(raw["cipher"])
		if !ok {
			return model.Node{}, "ss 缺少 cipher"
		}
		password, ok := asNonEmptyString(raw["password"])
		if !ok {
			return model.Node{}, "ss 缺少 password"
		}
		fields["cipher"] = cipher
		fields["password"] = password
		if plugin, ok := asNonEmptyString(raw["plugin"]); ok {
			switch strings.ToLower(plugin) {
			case "obfs", "obfs-local", "v2ray-plugin":
				fields["plugin"] = plugin
			default:
				return model.Node{}, "不支持的 ss 插件(" + plugin + ")"
			}
			if po, ok := asStringMap(raw["plugin-opts"]); ok {
				clean := map[string]any{}
				copyString(clean, po, "mode")
				copyString(clean, po, "host")
				copyString(clean, po, "path")
				copyBool(clean, po, "tls")
				copyBool(clean, po, "mux")
				if len(clean) > 0 {
					fields["plugin-opts"] = clean
				}
			}
		}

	case "trojan":
		password, ok := asNonEmptyString(raw["password"])
		if !ok {
			return model.Node{}, "trojan 缺少 password"
		}
		fields["password"] = password
		copyString(fields, raw, "sni")
		copyStringSlice(fields, raw, "alpn")
		copyBool(fields, raw, "skip-cert-verify")
		copyString(fields, raw, "client-fingerprint")
		if reason := copyTransport(fields, raw); reason != "" {
			return model.Node{}, reason
		}

	case "vless":
		uuid, ok := asNonEmptyString(raw["uuid"])
		if !ok {
			return model.Node{}, "vless 缺少 uuid"
		}
		fields["uuid"] = uuid
		copyString(fields, raw, "flow")
		copyBool(fields, raw, "tls")
		copyString(fields, raw, "servername")
		copyStringSlice(fields, raw, "alpn")
		copyBool(fields, raw, "skip-cert-verify")
		copyString(fields, raw, "client-fingerprint")
		if ro, ok := asStringMap(raw["reality-opts"]); ok {
			clean := map[string]any{}
			copyString(clean, ro, "public-key")
			copyString(clean, ro, "short-id")
			if len(clean) > 0 {
				fields["reality-opts"] = clean
			}
		}
		if reason := copyTransport(fields, raw); reason != "" {
			return model.Node{}, reason
		}

	case "vmess":
		uuid, ok := asNonEmptyString(raw["uuid"])
		if !ok {
			return model.Node{}, "vmess 缺少 uuid"
		}
		fields["uuid"] = uuid
		if aid, ok := asNonNegInt(raw["alterId"]); ok {
			fields["alterId"] = aid
		} else {
			fields["alterId"] = 0
		}
		if c, ok := asNonEmptyString(raw["cipher"]); ok {
			fields["cipher"] = c
		} else {
			fields["cipher"] = "auto"
		}
		copyBool(fields, raw, "tls")
		copyString(fields, raw, "servername")
		copyStringSlice(fields, raw, "alpn")
		copyBool(fields, raw, "skip-cert-verify")
		copyString(fields, raw, "client-fingerprint")
		if reason := copyTransport(fields, raw); reason != "" {
			return model.Node{}, reason
		}

	case "http", "socks5":
		copyString(fields, raw, "username")
		copyString(fields, raw, "password")
		copyBool(fields, raw, "tls")
		copyString(fields, raw, "sni")
		copyBool(fields, raw, "skip-cert-verify")
	}

	return model.Node{
		Name:   name,
		Type:   proto,
		Server: server,
		Port:   port,
		Fields: fields,
	}, ""
}

func copyTransport(dst, src map[string]any) string {
	netType, ok := asNonEmptyString(src["network"])
	if !ok {
		return ""
	}
	netType = strings.ToLower(netType)
	switch netType {
	case "tcp", "ws", "grpc":
		dst["network"] = netType
	default:
		return "不支持的传输方式(" + netType + ")"
	}
	if netType == "ws" {
		if ws, ok := asStringMap(src["ws-opts"]); ok {
			clean := map[string]any{}
			copyString(clean, ws, "path")
			if hdrs, ok := asStringMap(ws["headers"]); ok {
				hClean := map[string]string{}
				for k, v := range hdrs {
					if s, ok := asNonEmptyString(v); ok {
						hClean[k] = s
					}
				}
				if len(hClean) > 0 {
					clean["headers"] = hClean
				}
			}
			if len(clean) > 0 {
				dst["ws-opts"] = clean
			}
		}
	}
	if netType == "grpc" {
		if grpc, ok := asStringMap(src["grpc-opts"]); ok {
			clean := map[string]any{}
			copyString(clean, grpc, "grpc-service-name")
			if len(clean) > 0 {
				dst["grpc-opts"] = clean
			}
		}
	}
	return ""
}

func isLoopbackOrUnspecified(host string) bool {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.IsLoopback() || ip.IsUnspecified()
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.IsUnspecified()
	}
	return false
}

func asNonEmptyString(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	s = strings.TrimSpace(s)
	return s, s != ""
}

func asPort(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, x >= 1 && x <= 65535
	case int64:
		return int(x), x >= 1 && x <= 65535
	case float64:
		p := int(x)
		return p, float64(p) == x && p >= 1 && p <= 65535
	case string:
		p, err := strconv.Atoi(strings.TrimSpace(x))
		return p, err == nil && p >= 1 && p <= 65535
	default:
		return 0, false
	}
}

func asNonNegInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, x >= 0
	case int64:
		return int(x), x >= 0
	case float64:
		n := int(x)
		return n, float64(n) == x && n >= 0
	default:
		return 0, false
	}
}

func asStringMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func copyString(dst, src map[string]any, key string) {
	if s, ok := asNonEmptyString(src[key]); ok {
		dst[key] = s
	}
}

func copyBool(dst, src map[string]any, key string) {
	if b, ok := src[key].(bool); ok {
		dst[key] = b
	}
}

func copyStringSlice(dst, src map[string]any, key string) {
	raw, ok := src[key].([]any)
	if !ok {
		return
	}
	var out []string
	for _, item := range raw {
		if s, ok := asNonEmptyString(item); ok {
			out = append(out, s)
		}
	}
	if len(out) > 0 {
		dst[key] = out
	}
}
