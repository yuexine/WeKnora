package main

import (
	"github.com/Tencent/WeKnora/extensions/router/internal/config"

	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math/rand/v2"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var model = config.Value("WK_MODEL_QWEN", "qwen")
var target string

const (
	maxBody     = 16 << 20
	maxRequests = 20
	maxBytes    = 96 << 20
	maxRetries  = 4
)

type stats struct {
	admitted, queued, expired, retried, recovered, limited, rejected, canceled, ok, failed, streamed, high atomic.Int64
}
type waiter struct {
	ready       chan struct{}
	interactive bool
}
type gate struct {
	mu             sync.Mutex
	inFlight, peak int
	ctrl           adaptive
	wait           []*waiter
	consecutive    int
	n, bytes       int
	stats
}

func (g *gate) reserve(n int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.n >= maxRequests || g.bytes+n > maxBytes {
		g.rejected.Add(1)
		return false
	}
	g.n++
	g.bytes += n
	return true
}
func (g *gate) free(n int) { g.mu.Lock(); g.n--; g.bytes -= n; g.mu.Unlock() }

// Caller holds mu. Prefer streams, but serve a batch after three streams.
func (g *gate) next() {
	idx := 0
	for i, w := range g.wait {
		if w.interactive == (g.consecutive < 3) {
			idx = i
			break
		}
	}
	w := g.wait[idx]
	g.wait = append(g.wait[:idx], g.wait[idx+1:]...)
	if w.interactive {
		g.consecutive++
	} else {
		g.consecutive = 0
	}
	g.inFlight++
	g.peak = max(g.peak, g.inFlight)
	close(w.ready)
}

func (g *gate) schedule(now time.Time) {
	a := &g.ctrl
	if g.inFlight == 0 && len(g.wait) == 0 {
		g.consecutive = 0
	}
	if len(g.wait) > 0 && g.inFlight >= a.target && a.maximum > 1 && a.target < min(a.maximum, a.allowance) &&
		!a.lastOK.IsZero() && now.Sub(a.lastOK) <= staleAfter && !now.Before(a.nextRise) &&
		(a.target == 1 || a.successes >= 4) {
		a.target++
		a.increases++
		a.nextRise = now.Add(rampInterval)
		a.successes = 0
		a.signal = "demand"
	}
	for len(g.wait) > 0 && g.inFlight < a.limit(now) {
		g.next()
	}
}
func (g *gate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inFlight--
	g.schedule(time.Now())
}
func (g *gate) enter(ctx context.Context, interactive bool) error {
	g.mu.Lock()
	if ctx.Err() != nil {
		g.mu.Unlock()
		return ctx.Err()
	}
	w := &waiter{make(chan struct{}), interactive}
	g.wait = append(g.wait, w)
	g.schedule(time.Now())
	select {
	case <-w.ready:
		g.mu.Unlock()
		return nil
	default:
	}
	g.queued.Add(1)
	if int64(len(g.wait)) > g.high.Load() {
		g.high.Store(int64(len(g.wait)))
	}
	g.mu.Unlock()
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
		g.mu.Lock()
		defer g.mu.Unlock()
		for i, t := range g.wait {
			if t == w {
				g.wait = append(g.wait[:i], g.wait[i+1:]...)
				return ctx.Err()
			}
		}
		g.inFlight-- // cancellation raced a grant
		g.schedule(time.Now())
		return ctx.Err()
	}
}
func (g *gate) snapshot() map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	a := &g.ctrl
	return map[string]any{
		"version": 1, "active": g.inFlight > 0, "waiting": len(g.wait), "outstanding": g.n,
		"adaptive": a.maximum > 0, "inflight": g.inFlight, "peak": g.peak,
		"limit": a.limit(now), "max_parallel": max(1, a.maximum), "target": a.target,
		"quota_fresh": !a.lastOK.IsZero() && now.Sub(a.lastOK) <= staleAfter,
		"probes":      a.probes, "probe_errors": a.probeErrors, "increases": a.increases, "decreases": a.decreases,
		"last_signal": a.signal, "quota_ceiling": a.allowance,
		"high_water": g.high.Load(), "admitted": g.admitted.Load(), "queued": g.queued.Load(),
		"expired": g.expired.Load(), "retries": g.retried.Load(), "recovered": g.recovered.Load(),
		"upstream_429": g.limited.Load(), "overloaded": g.rejected.Load(), "canceled": g.canceled.Load(),
		"ok": g.ok.Load(), "other_errors": g.failed.Load(), "streamed": g.streamed.Load(),
	}
}
func delay(value string, i int, now time.Time) time.Duration {
	d := time.Second << i
	if n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 63); err == nil {
		if n > 60 {
			return time.Hour
		}
		d = max(d, time.Duration(n)*time.Second)
	} else if t, err := http.ParseTime(value); err == nil {
		d = max(d, t.Sub(now))
	}
	return d + time.Duration(rand.Int64N(int64(500*time.Millisecond)))
}

type retryTransport struct {
	base    http.RoundTripper
	g       *gate
	backoff func(string, int, time.Time) time.Duration
}

// Only retry a complete, explicit gateway rejection, before any downstream
// headers are sent. Never replay a timeout, a broken stream or an accepted job.
func (t retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != "POST" {
		return t.base.RoundTrip(req)
	}
	start := time.Now()
	for i := 0; ; i++ {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		next := req.Clone(req.Context())
		if i > 0 {
			var err error
			next.Body, err = req.GetBody()
			if err != nil {
				return nil, err
			}
			t.g.retried.Add(1)
		}
		begin := time.Now()
		resp, err := t.base.RoundTrip(next)
		if err == nil {
			t.g.feedback(resp.StatusCode, time.Since(begin))
		} else if req.Context().Err() == nil {
			t.g.feedback(0, 0)
		}
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != 429 {
			if i > 0 && resp.StatusCode >= 200 && resp.StatusCode < 300 {
				t.g.recovered.Add(1)
			}
			return resp, nil
		}
		t.g.limited.Add(1)
		if i >= maxRetries {
			return resp, nil
		}
		wait := t.backoff(resp.Header.Get("Retry-After"), i, time.Now())
		if time.Since(start)+wait > 45*time.Second {
			return resp, nil
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 8193))
		if err != nil {
			resp.Body.Close()
			return nil, err
		}
		var msg struct {
			Error struct{ Type, Message string }
		}
		if len(data) > 8192 || json.Unmarshal(data, &msg) != nil || msg.Error.Type != "gateway_error" ||
			(msg.Error.Message != "Inference queue full" && msg.Error.Message != "Busy" &&
				!(msg.Error.Message == "Key limit reached" && resp.Header.Get("Retry-After") == "3" && i < 2)) {
			resp.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(data), resp.Body), resp.Body}
			return resp, nil
		}
		resp.Body.Close()
		timer := time.NewTimer(wait)
		select {
		case <-req.Context().Done():
			timer.Stop()
			return nil, req.Context().Err()
		case <-timer.C:
		}
	}
}
func reject(w http.ResponseWriter, n int) {
	w.Header().Set("Content-Type", "application/json")
	if n == 429 {
		w.Header().Set("Retry-After", "5")
	}
	w.WriteHeader(n)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": http.StatusText(n), "type": "weknora_queue", "code": n}})
}

type service struct {
	*gate
	proxy          *httputil.ReverseProxy
	queueTimeout   time.Duration
	quotaURL       string
	quotaTransport http.RoundTripper
}

func newService(endpoint string, tr http.RoundTripper, backoff func(string, int, time.Time) time.Duration) *service {
	u, err := url.Parse(endpoint)
	if err != nil {
		panic(err)
	}
	g := &gate{}
	p := &httputil.ReverseProxy{
		Transport: retryTransport{tr, g, backoff}, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(u)
			p.Out.Host = u.Host
			p.Out.Header = make(http.Header)
			p.Out.Trailer = nil
			for _, h := range []string{"Authorization", "Content-Type", "Accept"} {
				if v := p.In.Header.Get(h); v != "" {
					p.Out.Header.Set(h, v)
				}
			}
			p.Out.Header.Set("User-Agent", "wk-qwen-queue/1")
		},
		ModifyResponse: func(r *http.Response) error {
			if r.StatusCode >= 300 && r.StatusCode < 400 {
				return errors.New("unexpected redirect")
			}
			if r.Request != nil && r.Request.Method == "POST" {
				if r.StatusCode >= 200 && r.StatusCode < 300 {
					g.ok.Add(1)
				} else {
					g.failed.Add(1)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				g.failed.Add(1)
				reject(w, 502)
			}
		},
	}
	return &service{gate: g, proxy: p, queueTimeout: config.Duration("WKQ_QUEUE_TIMEOUT", 100*time.Second), quotaURL: endpoint + "/v1/gateway/quota", quotaTransport: tr}
}
func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == "GET" && r.URL.Path == "/health" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(s.snapshot())
		return
	}
	if r.URL.IsAbs() || r.URL.RawPath != "" || r.URL.RawQuery != "" || len(r.Trailer) > 0 || r.Header.Get("Upgrade") != "" || r.Header.Get("Content-Encoding") != "" {
		reject(w, 400)
		return
	}
	if len(r.Header.Values("Authorization")) != 1 || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer sk-") {
		reject(w, 401)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/v1/models" && r.ContentLength == 0 {
		s.proxy.ServeHTTP(w, r)
		return
	}
	if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" && r.URL.Path != "/v1/completions" {
		reject(w, 404)
		return
	}
	typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if typ != "application/json" {
		reject(w, 415)
		return
	}
	if r.ContentLength > maxBody {
		reject(w, 413)
		return
	}
	size := int(r.ContentLength)
	if size < 0 {
		size = maxBody
	}
	if !s.reserve(size) {
		reject(w, 429)
		return
	}
	defer s.free(size)
	var data []byte
	var err error
	if r.ContentLength >= 0 {
		data = make([]byte, size)
		_, err = io.ReadFull(r.Body, data)
	} else {
		data, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	}
	r.Body.Close()
	if err != nil {
		reject(w, 413)
		return
	}
	var meta struct {
		Model  string
		Stream bool
	}
	if json.Unmarshal(data, &meta) != nil || meta.Model != model {
		reject(w, 400)
		return
	}
	if s.ctrl.maximum > 0 {
		monitorCtx, stop := context.WithCancel(r.Context())
		defer stop()
		go s.monitor(monitorCtx, r.Header.Get("Authorization"))
	}
	ctx, done := context.WithTimeout(r.Context(), s.queueTimeout)
	err = s.enter(ctx, meta.Stream)
	done()
	if err != nil {
		if r.Context().Err() != nil {
			s.canceled.Add(1)
		} else {
			s.expired.Add(1)
			reject(w, 429)
		}
		return
	}
	defer s.leave()
	defer func() {
		if r.Context().Err() != nil {
			s.canceled.Add(1)
		}
	}()
	if r.Context().Err() != nil {
		return
	}
	s.admitted.Add(1)
	if meta.Stream {
		s.streamed.Add(1)
	}
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	r.Body, _ = r.GetBody()
	r.ContentLength = int64(len(data))
	r.TransferEncoding = nil
	s.proxy.ServeHTTP(w, r)
}
func main() {
	if len(os.Args) == 2 && os.Args[1] == "health" {
		c := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{}}
		r, err := c.Get("http://127.0.0.1:8787/health")
		if err != nil || r.StatusCode != 200 {
			os.Exit(1)
		}
		defer r.Body.Close()
		io.Copy(os.Stdout, r.Body)
		return
	}
	target = config.Origin("WK_GATEWAY_URL", "", true).String()
	cert, err := os.ReadFile(config.Value("WK_GATEWAY_CA", "/gateway-ca.crt"))
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(cert) {
		log.Fatal("CA unavailable")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		MaxIdleConnsPerHost: 6, IdleConnTimeout: 45 * time.Second, TLSHandshakeTimeout: 8 * time.Second, ResponseHeaderTimeout: config.Duration("WKQ_HEADER_TIMEOUT", 150*time.Second), DisableCompression: true}
	cap, err := configuredMax()
	if err != nil {
		log.Fatal(err)
	}
	svc := newService(target, tr, delay)
	svc.enable(cap)
	server := http.Server{Addr: ":8787", Handler: svc, ReadHeaderTimeout: 6 * time.Second, ReadTimeout: 40 * time.Second, IdleTimeout: 65 * time.Second, WriteTimeout: 30 * time.Minute, MaxHeaderBytes: 32 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	finished := make(chan struct{})
	go func() {
		<-stop.Done()
		ctx, done := context.WithTimeout(context.Background(), 150*time.Second)
		defer done()
		server.Shutdown(ctx)
		close(finished)
	}()
	if err := server.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal("listener unavailable")
	}
	<-finished
}
