// Package fixture provides loopback targets and fixed-destination CONNECT
// upstreams for the M1 core validation.
package fixture

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

const ioTimeout = 15 * time.Second

// Lab owns a pair of advertised target URLs and two independently stoppable
// upstreams. New registers all resources with t.Cleanup.
type Lab struct {
	A, B              *Upstream
	HTTPURL, HTTPSURL string
	cert              *x509.Certificate
	mu                sync.Mutex
	counts            Counts
}

// Counts records requests received at the target handlers, excluding /health.
type Counts struct{ Direct, A, B int }

// Counts returns a consistent snapshot across both protocols and all three routes.
func (l *Lab) Counts() Counts {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.counts
}

// TLSConfig returns a fresh client config trusting the standard httptest certificate.
// Hostname verification remains enabled; no process-wide trust is modified.
func (l *Lab) TLSConfig() *tls.Config {
	roots := x509.NewCertPool()
	roots.AddCert(l.cert)
	return &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
}

type origins struct{ http, https *httptest.Server }

// New starts loopback servers on ephemeral ports. Both URLs return DIRECT when
// dialed directly. CONNECT through A or B maps the same address to that route's origin.
func New(t *testing.T) *Lab {
	t.Helper()
	l := new(Lab)
	direct := l.origins(t, "DIRECT", &l.counts.Direct, nil)
	l.HTTPURL, l.HTTPSURL = direct.http.URL, direct.https.URL
	l.cert = direct.https.Certificate()
	start := func(label string, count *int) *Upstream {
		flag := &healthFlag{on: true}
		target := l.origins(t, label, count, flag)
		return newUpstream(t, flag, map[string]string{
			direct.http.Listener.Addr().String():  target.http.Listener.Addr().String(),
			direct.https.Listener.Addr().String(): target.https.Listener.Addr().String(),
		})
	}
	l.A = start("A", &l.counts.A)
	l.B = start("B", &l.counts.B)
	return l
}

func (l *Lab) origins(t *testing.T, label string, count *int, health *healthFlag) origins {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			if health != nil && !health.get() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		l.mu.Lock()
		*count++
		l.mu.Unlock()
		_, _ = io.WriteString(w, label)
	})
	start := func(secure bool) *httptest.Server {
		s := httptest.NewUnstartedServer(h)
		s.Config.ReadTimeout = ioTimeout
		s.Config.WriteTimeout = ioTimeout
		s.Config.IdleTimeout = ioTimeout
		if secure {
			s.StartTLS()
		} else {
			s.Start()
		}
		t.Cleanup(s.Close)
		return s
	}
	return origins{start(false), start(true)}
}
