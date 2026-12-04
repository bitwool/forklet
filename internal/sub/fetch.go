package sub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bitwool/forklet/internal/model"
)

const (
	DefaultFetchTimeout = 15 * time.Second
	DefaultMaxBytes     = 4 * 1024 * 1024 // 4 MiB
	maxRedirects        = 5
)

// FetchOptions configures HTTPS subscription retrieval.
type FetchOptions struct {
	Timeout  time.Duration
	MaxBytes int64
	Client   *http.Client // optional custom client (e.g. for TLS test servers)
}

// Fetch downloads a subscription body over HTTPS with size limit, timeout, and no HTTP downgrade on redirects.
func Fetch(ctx context.Context, rawURL string, opts FetchOptions) ([]byte, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return nil, errors.New("仅允许有效的 https:// 订阅地址")
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultFetchTimeout
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}

	var baseTransport http.RoundTripper
	if opts.Client != nil && opts.Client.Transport != nil {
		baseTransport = opts.Client.Transport
	} else {
		baseTransport = &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			TLSHandshakeTimeout: 10 * time.Second,
		}
	}

	client := &http.Client{
		Transport: baseTransport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("重定向次数过多")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return errors.New("重定向尝试降级到非 HTTPS 协议，已拦截")
			}
			return nil
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败 (%s)", model.MaskURL(rawURL))
	}
	req.Header.Set("User-Agent", "clash.meta/1.19.34 Forklet/0.1")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("拉取订阅失败 (%s): %s", model.MaskURL(rawURL), sanitizeFetchErr(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("订阅返回非 200 状态码 (%s): HTTP %d", model.MaskURL(rawURL), resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取订阅响应失败 (%s)", model.MaskURL(rawURL))
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("订阅响应超过大小限制 (%d 字节)", maxBytes)
	}
	return data, nil
}

func sanitizeFetchErr(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return urlErr.Err.Error()
	}
	return err.Error()
}
