package fixture

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

// Upstream is an HTTP CONNECT listener. Addr is a TCP host:port, not a URL.
type Upstream struct {
	Addr string

	listener net.Listener
	limit    time.Time
	routes   map[string]string // exact advertised authority -> private loopback origin
	health   *healthFlag
	wg       sync.WaitGroup
	once     sync.Once
	mu       sync.Mutex
	active   map[net.Conn]struct{} // nil after Close
}

func newUpstream(t *testing.T, health *healthFlag, routes map[string]string) *Upstream {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	limit, _ := t.Deadline()
	u := &Upstream{Addr: ln.Addr().String(), listener: ln, limit: limit, routes: routes, health: health, active: make(map[net.Conn]struct{})}
	u.wg.Add(1)
	go func() {
		defer u.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if !u.track(c) {
				return
			}
			u.wg.Add(1)
			go func() {
				defer u.wg.Done()
				defer u.release(c)
				u.handle(c)
			}()
		}
	}()
	t.Cleanup(u.Close)
	return u
}

// SetHealthy flips only the /health responses served behind this route between
// 204 and 503. Data requests keep working, which separates probe failure from
// path failure.
func (u *Upstream) SetHealthy(healthy bool) { u.health.set(healthy) }

// Close stops accepting connections, breaks active tunnels, and waits for their
// handlers. It is safe to call repeatedly, including from concurrent goroutines.
func (u *Upstream) Close() {
	u.once.Do(func() {
		u.listener.Close()
		u.mu.Lock()
		for c := range u.active {
			c.Close()
		}
		u.active = nil
		u.mu.Unlock()
		u.wg.Wait()
	})
}

func (u *Upstream) track(c net.Conn) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.active == nil {
		c.Close()
		return false
	}
	u.active[c] = struct{}{}
	return true
}

func (u *Upstream) release(c net.Conn) {
	c.Close()
	u.mu.Lock()
	delete(u.active, c)
	u.mu.Unlock()
}

// handle serves exactly one shape: mihomo's http outbound always sends
// "CONNECT <authority> HTTP/1.1", for data requests and health checks alike,
// and the mapped origin answers /health according to the route's health flag.
func (u *Upstream) handle(client net.Conn) {
	deadline := time.Now().Add(ioTimeout)
	if !u.limit.IsZero() && u.limit.Before(deadline) {
		deadline = u.limit
	}
	_ = client.SetDeadline(deadline)
	reader := bufio.NewReader(client)
	req, err := http.ReadRequest(reader)
	if err != nil {
		return
	}
	if req.Method != http.MethodConnect {
		reject(client, http.StatusMethodNotAllowed, "CONNECT only")
		return
	}
	backendAddr, ok := u.routes[req.Host]
	if !ok {
		reject(client, http.StatusForbidden, "destination not allowed")
		return
	}
	backend, err := net.DialTimeout("tcp4", backendAddr, time.Until(deadline))
	if err != nil {
		reject(client, http.StatusBadGateway, "upstream dial failed")
		return
	}
	if !u.track(backend) {
		return
	}
	defer u.release(backend)
	_ = backend.SetDeadline(deadline)
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Use reader, not client: the first tunnel bytes may follow CONNECT in one packet.
		_, _ = io.Copy(backend, reader)
		if tc, ok := backend.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	_, _ = io.Copy(client, backend)
	client.Close() // unblock the upload before returning
	backend.Close()
	<-done
}

func reject(w io.Writer, code int, msg string) {
	_, _ = fmt.Fprintf(w, "HTTP/1.1 %d %s\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s",
		code, http.StatusText(code), len(msg), msg)
}

// healthFlag guards the probe result one route reports for /health.
type healthFlag struct {
	mu sync.Mutex
	on bool
}

func (h *healthFlag) set(on bool) {
	h.mu.Lock()
	h.on = on
	h.mu.Unlock()
}

func (h *healthFlag) get() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.on
}
