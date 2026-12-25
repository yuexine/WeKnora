package main

import (
	"github.com/Tencent/WeKnora/extensions/router/internal/config"

	"bytes"
	"context"
	"crypto/sha256"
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
	auto        = "wk-auto"
	maxBody     = 16 << 20
	maxRequests = 32
	maxBytes    = 96 << 20
	maxRetries  = 4
)

type stats struct {
	admitted, queued, expired, retried, recovered, limited, rejected, canceled, ok, failed, streamed, high atomic.Int64
}

const (
	qwen = iota
	glm
	deep
)

var names = [3]string{model, config.Value("WK_MODEL_GLM", "glm"), config.Value("WK_MODEL_DEEPSEEK", "deepseek")}

// Reserve a slot for the serial Qwen/OCR lane, even when that lane is
// entered directly. GLM and DeepSeek may borrow capacity from one another.
var maxNonQwen = config.Limit("WK_TEXT_NON_VISION_LIMIT", 7)

var headerTimeout = config.Duration("WK_TEXT_HEADER_TIMEOUT", 20*time.Minute)
var shortYield = time.Duration(config.Limit("WK_TEXT_YIELD_SECONDS", 3)) * time.Second
var limits = [3]int{config.Limit("WK_TEXT_QWEN_LIMIT", 1), config.Limit("WK_TEXT_GLM_LIMIT", 3), config.Limit("WK_TEXT_DEEPSEEK_LIMIT", 5)}

func (g *gate) available(i int) bool {
	return g.in[i] < limits[i] && (i == qwen || g.in[glm]+g.in[deep] < maxNonQwen)
}

type meta struct {
	Model    string `json:"model"`
	Stream   bool   `json:"stream"`
	Messages []struct {
		Role    string
		Content json.RawMessage
	} `json:"messages"`
	Tools json.RawMessage `json:"tools"`
}
type job struct {
	pin                          int // -1 means a new, eligible text request
	stream, auto, vision, follow bool
	digest                       [32]byte
	tools                        bool
	selected                     int
	ready                        chan struct{}
	start                        time.Time
	deferred                     time.Time
}
type binding struct {
	idx  int
	when time.Time
}
type gate struct {
	shortDemand func() bool
	wake        *time.Timer
	delayed     uint64

	qbusy    atomic.Bool
	qbacklog atomic.Int64

	mu                                    sync.Mutex
	wait                                  []*job
	n, bytes, consecutive                 int
	in, peak, requests, automated, errors [3]int
	until                                 [3]time.Time
	binds                                 map[[32]byte]binding
	highActive, vision, waitingMax        int
	waitUS, waitMaxUS                     int64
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

func classify(data []byte) (*job, error) {
	var m meta
	if json.Unmarshal(data, &m) != nil {
		return nil, errors.New("invalid")
	}
	a := &job{pin: -1, auto: m.Model == auto, stream: m.Stream, ready: make(chan struct{}), start: time.Now(), selected: -1}
	if !a.auto {
		for i, v := range names {
			if v == m.Model {
				a.pin = i
			}
		}
		if a.pin < 0 {
			return nil, errors.New("unknown model")
		}
	}
	// Do not route a request containing any non-text part to a text-only model.
	for _, message := range m.Messages {
		c := bytes.TrimSpace(message.Content)
		if message.Role == "user" {
			a.digest = sha256.Sum256(c)
			a.follow = false
		}
		if message.Role == "tool" {
			a.follow = true
		}
		if len(c) == 0 || c[0] == '"' || bytes.Equal(c, []byte("null")) {
			continue
		}
		var parts []struct{ Type string }
		if json.Unmarshal(c, &parts) != nil {
			a.vision = true
			continue
		}
		for _, part := range parts {
			if part.Type != "text" && part.Type != "input_text" {
				a.vision = true
			}
		}
	}
	if a.auto && (a.vision || len(data) > 4<<20) {
		a.pin = qwen
	}
	a.tools = len(m.Tools) > 2 && a.digest != [32]byte{}
	return a, nil
}
func (g *gate) candidate(a *job) int {
	if a.pin >= 0 {
		if g.available(a.pin) {
			return a.pin
		}
		return -1
	}
	// Give vision and explicitly selected models their lane. New automatic streams
	// can use another idle lane before an occupied one is released.
	now := time.Now()
	order := [3]int{qwen, deep, glm}
	if g.in[deep] >= 1 && a.tools {
		order = [3]int{qwen, glm, deep}
	}
	if g.qbusy.Load() {
		order = [3]int{deep, glm, qwen}
		if g.in[deep] >= 1 && a.tools {
			order = [3]int{glm, deep, qwen}
		}
	}
	for _, i := range order {
		if i == qwen && g.qbusy.Load() && (!now.Before(g.until[deep]) || !now.Before(g.until[glm])) {
			continue
		}
		if !g.available(i) || now.Before(g.until[i]) {
			continue
		}
		held := 0
		for _, w := range g.wait {
			if w.pin == i {
				held++
			}
		}
		if limits[i]-g.in[i] > held {
			return i
		}
	}
	// No healthy choice: do not discard work. A cooled model is tried again
	// only if all compatible routes are cooling down.
	if now.Before(g.until[0]) && now.Before(g.until[1]) && now.Before(g.until[2]) {
		for _, i := range order {
			if g.available(i) {
				return i
			}
		}
	}
	return -1
}

// A local file carries only a heartbeat. Its mount is read-only here.
// Failed or stale signals preserve the original scheduling policy.
func demandAt(file string, now time.Time) bool {
	st, err := os.Stat(file)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	age := now.Sub(st.ModTime())
	return age >= 0 && age < 1500*time.Millisecond
}

// The retrieval worker signals only when the entire key is at its
// last free permit or above. Its gateway snapshot includes Qwen4 requests
// sent outside this router. No reservation at ordinary load.
func (g *gate) yieldToShort(w *job, now time.Time) bool {
	if w.stream || g.shortDemand == nil || !g.shortDemand() {
		return false
	}
	if w.deferred.IsZero() {
		w.deferred = now
		g.delayed++
	}
	// Bound the extra deferral independently for each eligible job.
	if now.Sub(w.deferred) >= shortYield {
		return false
	}
	if g.wake == nil {
		g.wake = time.AfterFunc(80*time.Millisecond, func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.wake = nil
			g.schedule()
		})
	}
	return true
}

func (g *gate) schedule() {
	for len(g.wait) > 0 {
		pick, chosen := -1, -1
		for pos, w := range g.wait {
			i := g.candidate(w)
			if i < 0 || g.yieldToShort(w, time.Now()) {
				continue
			}
			if pick < 0 {
				pick, chosen = pos, i
			}
			if w.stream == (g.consecutive < 3) {
				pick, chosen = pos, i
				break
			}
		}
		if pick < 0 {
			return
		}
		a := g.wait[pick]
		g.wait = append(g.wait[:pick], g.wait[pick+1:]...)
		a.selected = chosen
		g.in[chosen]++
		if a.stream {
			g.consecutive++
		} else {
			g.consecutive = 0
		}
		if a.tools && a.auto {
			if len(g.binds) >= 512 {
				for k, b := range g.binds {
					if time.Since(b.when) > 10*time.Minute {
						delete(g.binds, k)
					}
				}
				if len(g.binds) >= 512 {
					for k := range g.binds {
						delete(g.binds, k)
						break
					}
				}
			}
			g.binds[a.digest] = binding{chosen, time.Now()}
		}
		g.peak[chosen] = max(g.peak[chosen], g.in[chosen])
		g.highActive = max(g.highActive, g.in[0]+g.in[1]+g.in[2])
		g.requests[chosen]++
		if a.auto {
			g.automated[chosen]++
			if chosen != qwen && g.qbusy.Load() {
				g.qbacklog.Add(1)
			}
		}
		if a.vision {
			g.vision++
		}
		tm := time.Since(a.start).Microseconds()
		g.waitUS += tm
		g.waitMaxUS = max(g.waitMaxUS, tm)
		close(a.ready)
	}
}
func (g *gate) enter(ctx context.Context, a *job) error {
	g.mu.Lock()
	if ctx.Err() != nil {
		g.mu.Unlock()
		return ctx.Err()
	}
	if a.auto && a.pin < 0 && a.follow && a.tools {
		if b, ok := g.binds[a.digest]; ok && time.Since(b.when) < 10*time.Minute {
			a.pin = b.idx
		}
	}
	g.wait = append(g.wait, a)
	g.schedule()
	if a.selected < 0 {
		g.queued.Add(1)
		g.waitingMax = max(g.waitingMax, len(g.wait))
	}
	g.mu.Unlock()
	select {
	case <-a.ready:
		return nil
	case <-ctx.Done():
		g.mu.Lock()
		defer g.mu.Unlock()
		if a.selected >= 0 {
			g.in[a.selected]--
		} else {
			for i, j := range g.wait {
				if j == a {
					g.wait = append(g.wait[:i], g.wait[i+1:]...)
					break
				}
			}
		}
		g.schedule()
		return ctx.Err()
	}
}
func (g *gate) leave(a *job) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.in[a.selected]--
	g.schedule()
}
func (g *gate) cool(i int) {
	if i < 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.errors[i]++
	g.until[i] = time.Now().Add(20 * time.Second)
	time.AfterFunc(21*time.Second, func() { g.mu.Lock(); defer g.mu.Unlock(); g.schedule() })
}
func (g *gate) snapshot() map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return map[string]any{"version": 2, "short_deferred": g.delayed, "short_demand": g.shortDemand != nil && g.shortDemand(), "non_qwen_limit": maxNonQwen, "header_timeout_sec": int(headerTimeout.Seconds()), "qbusy": g.qbusy.Load(), "deferred_to_text": g.qbacklog.Load(), "models": names, "limits": limits, "active": g.in[0] + g.in[1] + g.in[2], "lanes": g.in, "peak": g.peak, "peak_total": g.highActive, "requests": g.requests, "auto": g.automated, "media": g.vision, "failures": g.errors, "waiting": len(g.wait), "high_water": g.waitingMax, "outstanding": g.n, "wait_us": g.waitUS, "wait_max_us": g.waitMaxUS, "queued": g.queued.Load(), "admitted": g.admitted.Load(), "ok": g.ok.Load(), "expired": g.expired.Load(), "overloaded": g.rejected.Load(), "retries": g.retried.Load(), "recovered": g.recovered.Load(), "upstream_429": g.limited.Load(), "other_errors": g.failed.Load(), "canceled_before_send": g.canceled.Load(), "streamed": g.streamed.Load()}
}

type selectedKey struct{}

func lane(r *http.Request) int {
	v, ok := r.Context().Value(selectedKey{}).(int)
	if ok {
		return v
	}
	return -1
}
func adapt(data []byte, j *job) ([]byte, error) {
	if !j.auto {
		return data, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	for key := range fields {
		if strings.EqualFold(key, "model") && key != "model" {
			return nil, errors.New("ambiguous model")
		}
	}
	fields["model"], _ = json.Marshal(names[j.selected])
	if j.selected != qwen {
		kw := map[string]json.RawMessage{}
		if raw := fields["chat_template_kwargs"]; raw != nil {
			if err := json.Unmarshal(raw, &kw); err != nil || kw == nil {
				return nil, errors.New("template parameters")
			}
		}
		if j.selected == glm {
			delete(kw, "enable_thinking")
			if v := string(kw["reasoning_effort"]); v == "" {
				kw["reasoning_effort"] = json.RawMessage(`"low"`)
			} else if v == `"medium"` {
				kw["reasoning_effort"] = json.RawMessage(`"high"`)
			} else if v == `"xhigh"` {
				kw["reasoning_effort"] = json.RawMessage(`"max"`)
			}
		} else {
			delete(kw, "reasoning_effort")
			if kw["enable_thinking"] == nil {
				kw["enable_thinking"] = json.RawMessage("false")
			}
		}
		fields["chat_template_kwargs"], _ = json.Marshal(kw)
	}
	return json.Marshal(fields)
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
		resp, err := t.base.RoundTrip(next)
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
		if i >= maxRetries || req.URL.Host == legacy.Host {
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
	proxy        *httputil.ReverseProxy
	queueTimeout time.Duration
}

func newService(endpoint string, tr http.RoundTripper, backoff func(string, int, time.Time) time.Duration) *service {
	u, err := url.Parse(endpoint)
	if err != nil {
		panic(err)
	}
	g := &gate{binds: map[[32]byte]binding{}}
	p := &httputil.ReverseProxy{
		Transport: retryTransport{tr, g, backoff}, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			dest := u
			if endpoint == target && lane(p.In) == qwen {
				dest = legacy
			}
			p.SetURL(dest)
			p.Out.Host = dest.Host
			p.Out.Header = make(http.Header)
			p.Out.Trailer = nil
			for _, h := range []string{"Authorization", "Content-Type", "Accept"} {
				if v := p.In.Header.Get(h); v != "" {
					p.Out.Header.Set(h, v)
				}
			}
			p.Out.Header.Set("User-Agent", "wk-router/2")
		},
		ModifyResponse: func(r *http.Response) error {
			if r.StatusCode >= 300 && r.StatusCode < 400 {
				return errors.New("unexpected redirect")
			}
			if r.Request != nil && r.Request.Method == "POST" {
				if r.StatusCode >= 200 && r.StatusCode < 300 {
					g.ok.Add(1)
					r.Header.Set("X-WK-Backend", names[lane(r.Request)])
				} else {
					g.failed.Add(1)
					if r.StatusCode >= 500 || r.StatusCode == 429 {
						g.cool(lane(r.Request))
					}
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				g.failed.Add(1)
				g.cool(lane(r))
				reject(w, 502)
			}
		},
	}
	return &service{g, p, config.Duration("WK_TEXT_QUEUE_TIMEOUT", 100*time.Second)}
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

	job, err := classify(data)
	if err != nil {
		reject(w, 400)
		return
	}
	ctx, done := context.WithTimeout(r.Context(), s.queueTimeout)
	err = s.enter(ctx, job)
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
	defer s.leave(job)
	if r.Context().Err() != nil {
		s.canceled.Add(1)
		return
	}
	data, err = adapt(data, job)
	if err != nil {
		reject(w, 400)
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), selectedKey{}, job.selected))
	s.admitted.Add(1)
	if job.stream {
		s.streamed.Add(1)
	}
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	r.Body, _ = r.GetBody()
	r.ContentLength = int64(len(data))
	r.TransferEncoding = nil
	s.proxy.ServeHTTP(w, r)
}

var legacy = config.Origin("WK_VISION_QUEUE_URL", "http://vision-queue:8787", false)

func (s *service) watchQueue(ctx context.Context, tr http.RoundTripper) {
	tick := time.NewTicker(650 * time.Millisecond)
	defer tick.Stop()
	for {
		c, stop := context.WithTimeout(ctx, 450*time.Millisecond)
		req, _ := http.NewRequestWithContext(c, "GET", legacy.String()+"/health", nil)
		resp, err := tr.RoundTrip(req)
		busy := true
		if err == nil {
			var status struct {
				Version     int
				Outstanding int
			}
			if resp.StatusCode == 200 && json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&status) == nil && status.Version == 1 {
				busy = status.Outstanding > 0
			}
			resp.Body.Close()
		}
		stop()
		if s.qbusy.Swap(busy) && !busy {
			s.mu.Lock()
			s.schedule()
			s.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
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
		MaxIdleConnsPerHost: 10, IdleConnTimeout: 45 * time.Second, TLSHandshakeTimeout: 8 * time.Second, ResponseHeaderTimeout: headerTimeout, DisableCompression: true}
	svc := newService(target, tr, delay)
	signalPath := config.Value("WK_DEMAND_FILE", "/run/wk-demand")
	svc.shortDemand = func() bool { return demandAt(signalPath, time.Now()) }
	server := http.Server{Addr: ":8787", Handler: svc, ReadHeaderTimeout: 6 * time.Second, ReadTimeout: 40 * time.Second, IdleTimeout: 65 * time.Second, WriteTimeout: config.Duration("WK_TEXT_WRITE_TIMEOUT", 30*time.Minute), MaxHeaderBytes: 32 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	go svc.watchQueue(stop, tr)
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
