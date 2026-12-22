package main

import (
	"github.com/Tencent/WeKnora/extensions/router/internal/config"

	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

var model = config.Value("WK_MODEL_QWEN", "qwen")
var target = config.Origin("WK_ROUTER_URL", "http://router:8787", false).String()

const (
	auto        = "wk-auto"
	wiki        = "wk-wiki-ds"
	maxRequests = 32
	maxBytes    = 96 << 20
	maxBody     = 16 << 20
)
const (
	qwen = iota
	glm
	deep
)

var names = [3]string{model, config.Value("WK_MODEL_GLM", "glm"), config.Value("WK_MODEL_DEEPSEEK", "deepseek")}
var limits = [3]int{1, 3, 5}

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
	reason, concise                   bool
	quick, expired, punctuation, page bool
	started                           time.Time

	pin                          int // -1 means a new, eligible text request
	stream, auto, vision, follow bool
	digest                       [32]byte
	tools, wiki, fixed, safe     bool
	selected                     int
}
type binding struct {
	idx  int
	when time.Time
}

type gate struct {
	brief                                                                           int
	reasoned                                                                        [3]int
	separated                                                                       int
	notify                                                                          chan struct{}
	streamClosed, serving, shortCount, latencyMs, terminal                          [3]int
	deferred, deadline, canceled, waitMs, waitMax, edited, punct, streamInterrupted int

	mu                                                                                       sync.Mutex
	n, bytes                                                                                 int
	counts, success, errors, empty, active, peak, autoCount                                  [3]int
	until                                                                                    [3]time.Time
	binds                                                                                    map[[32]byte]binding
	turn, retry, recovered, unresolved, media, wi, wiOK, overflow, pressure, avoided, bypass int
	upstream                                                                                 string
	c                                                                                        *http.Client
}

func newGate(url string, c *http.Client) *gate {
	return &gate{notify: make(chan struct{}), upstream: url, c: c, binds: map[[32]byte]binding{}}
}
func (g *gate) snapshot() map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return map[string]any{"version": 5, "limits": limits, "reasoned": g.reasoned, "separated": g.separated, "brief": g.brief, "short_text": g.shortCount, "short_active": g.serving, "short_ms": g.latencyMs, "closed_after_stop": g.streamClosed, "terminal": g.terminal, "interrupted": g.streamInterrupted, "deferred": g.deferred, "spilled": g.deadline, "canceled": g.canceled, "wait_ms": g.waitMs, "max_wait_ms": g.waitMax, "page_guidance": g.edited, "punctuation": g.punct, "models": names, "inflight": g.active, "active": g.n, "peak": g.peak, "requests": g.counts, "auto": g.autoCount, "success": g.success, "errors": g.errors, "empty": g.empty, "retried": g.retry, "recovered": g.recovered, "unresolved": g.unresolved, "media": g.media, "wiki": g.wi, "wiki_ok": g.wiOK, "overflow": g.overflow, "busy_fallback": g.pressure, "avoided_qwen": g.avoided, "unchecked_long_prefix": g.bypass}
}
func (g *gate) reserve(n int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.n >= maxRequests || g.bytes+n > maxBytes {
		g.overflow++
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
	a := &job{pin: -1, auto: m.Model == auto, stream: m.Stream, selected: -1}
	if m.Model == wiki {
		a.pin = deep
		a.wiki = true
	} else if !a.auto {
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
	var ext struct {
		Functions  json.RawMessage `json:"functions"`
		ToolChoice json.RawMessage `json:"tool_choice"`
		N          int
	}
	if json.Unmarshal(data, &ext) != nil {
		return nil, errors.New("invalid options")
	}
	a.safe = len(m.Tools) <= 2 && len(ext.Functions) <= 2 && len(ext.ToolChoice) == 0 && !a.follow && !a.vision && len(m.Messages) > 0 && ext.N <= 1
	a.fixed = a.pin >= 0
	a.quick = a.auto && a.safe && !a.fixed && len(data) <= 65536 && !a.tools
	if a.quick {
		for _, msg := range m.Messages {
			if msg.Role == "user" {
				a.punctuation = !mentionsPunctuation(string(msg.Content))
				a.reason, a.concise = intent(msg.Content)
			}
		}
	}
	return a, nil
}
func adapt(data []byte, j *job) ([]byte, error) {
	if !j.auto && !j.wiki {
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
	if j.wiki {
		j.page = guidePage(fields)
	}
	if j.selected != qwen {
		kw := map[string]json.RawMessage{}
		if raw := fields["chat_template_kwargs"]; raw != nil {
			if err := json.Unmarshal(raw, &kw); err != nil || kw == nil {
				return nil, errors.New("template parameters")
			}
		}
		if j.selected == glm {
			delete(kw, "enable_thinking")
			if v := string(kw["reasoning_effort"]); v == "" && j.reason {
				kw["reasoning_effort"] = json.RawMessage(`"high"`)
			} else if v == "" {
				kw["reasoning_effort"] = json.RawMessage(`"low"`)
			} else if v == `"medium"` {
				kw["reasoning_effort"] = json.RawMessage(`"high"`)
			} else if v == `"xhigh"` {
				kw["reasoning_effort"] = json.RawMessage(`"max"`)
			}
			if fields["reasoning_effort"] == nil {
				fields["reasoning_effort"] = kw["reasoning_effort"]
			}
		} else {
			delete(kw, "reasoning_effort")
			if j.quick && j.reason {
				// Use the model's native reasoning template for calculations.
				delete(kw, "enable_thinking")
			} else if j.wiki || kw["enable_thinking"] == nil {
				kw["enable_thinking"] = json.RawMessage("false")
			}
		}
		if len(kw) == 0 {
			delete(fields, "chat_template_kwargs")
		} else {
			fields["chat_template_kwargs"], _ = json.Marshal(kw)
		}
	}
	return json.Marshal(fields)
}
func reject(w http.ResponseWriter, n int) {
	w.Header().Set("Content-Type", "application/json")
	if n == 429 {
		w.Header().Set("Retry-After", "5")
	}
	w.WriteHeader(n)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": http.StatusText(n), "type": "weknora_queue", "code": n}})
}

// The previous gate remains the sole authority for shared per-model limits.
// A short local read includes older in-flight clients and explicit choices.
type load struct {
	Version int
	Lanes   [3]int
	Qbusy   bool
	Waiting int
}

func (g *gate) observe(ctx context.Context) (v load) {
	ctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	q, _ := http.NewRequestWithContext(ctx, "GET", g.upstream+"/health", nil)
	r, e := g.c.Do(q)
	if e == nil {
		defer r.Body.Close()
		if r.StatusCode == 200 && json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&v) == nil && v.Version == 2 {
			return v
		}
	}
	return load{Qbusy: true}
}
func (g *gate) choose(a *job, v load, avoid int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	i := a.pin
	if a.auto && a.tools && a.follow && i < 0 {
		if b, ok := g.binds[a.digest]; ok && now.Sub(b.when) < 10*time.Minute {
			i = b.idx
		}
	}
	if i < 0 {
		blocked := func(m int) bool {
			return (m != qwen && v.Lanes[glm]+v.Lanes[deep] >= 7) || m == avoid || now.Before(g.until[m]) || max(v.Lanes[m], g.active[m]) >= limits[m] || (m == qwen && v.Qbusy)
		}
		if a.quick {
			// Use at most three GLM slots on the shared gateway. Keep short
			// jobs unbound while another request is about to finish.
			deepLimit := 2
			if v.Lanes[deep]-g.serving[deep] >= 2 {
				deepLimit = 1
			}
			switch {
			case a.reason && !blocked(deep) && g.serving[deep] < 3:
				i = deep
			case !blocked(glm):
				i = glm
			case !blocked(qwen):
				i = qwen
			case !blocked(deep) && g.serving[deep] < deepLimit:
				i = deep
			case !a.expired:
				return -1
			case avoid != deep && !now.Before(g.until[deep]) && v.Lanes[deep] < limits[deep] && g.active[deep] < limits[deep]:
				i = deep
				// If the physical DeepSeek lanes are full of long documents,
			// queue behind a short GLM generation instead of a Wiki page.
			case avoid != deep && g.serving[deep] > 0 && !a.reason && g.active[glm] >= 1 && !now.Before(g.until[deep]):
				i = deep
			case avoid != glm && !now.Before(g.until[glm]) && (g.active[glm] < limits[glm]+1 || v.Lanes[deep] >= limits[deep] && g.serving[glm] > 0 && g.serving[deep] == 0):
				i = glm
			case avoid != deep:
				i = deep
			default:
				i = glm
			}
		} else {
			order := [4]int{glm, deep, qwen, glm}
			off := g.turn
			g.turn = (g.turn + 1) % len(order)
			for k := range order {
				m := order[(k+off)%len(order)]
				if !blocked(m) {
					i = m
					break
				}
			}
			if i < 0 {
				i = deep
				if avoid == deep {
					i = glm
				}
				g.pressure++
			}
		}
		if i != qwen && v.Qbusy {
			g.avoided++
		}
	}
	if a.concise {
		g.brief++
	}
	if a.reason {
		g.reasoned[i]++
	}
	if a.quick {
		g.shortCount[i]++
		g.serving[i]++
		a.started = now
	}
	if a.auto && a.tools {
		if len(g.binds) >= 512 {
			for k, b := range g.binds {
				if now.Sub(b.when) > 10*time.Minute {
					delete(g.binds, k)
				}
			}
		}
		if len(g.binds) >= 512 {
			for k := range g.binds {
				delete(g.binds, k)
				break
			}
		}
		g.binds[a.digest] = binding{i, now}
	}
	g.counts[i]++
	g.active[i]++
	g.peak[i] = max(g.peak[i], g.active[i])
	if a.auto {
		g.autoCount[i]++
	}
	if a.vision {
		g.media++
	}
	if a.wiki {
		g.wi++
	}
	a.selected = i
	return i
}
func (g *gate) finish(a *job, code int, empty bool, retry bool, unchecked bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := a.selected
	g.active[i]--
	if a.quick {
		g.serving[i]--
		g.latencyMs[i] += int(time.Since(a.started).Milliseconds())
	}
	if a.page {
		g.edited++
	}
	close(g.notify)
	g.notify = make(chan struct{})
	if code == 498 {
		g.streamClosed[i]++
		code = 200
	}
	if code == 499 {
		g.streamInterrupted++
	}
	if code == 200 && !empty {
		g.terminal[i]++
	}
	if unchecked {
		g.bypass++
	}
	if empty {
		g.empty[i]++
		g.until[i] = time.Now().Add(10 * time.Second)
		return
	}
	if code < 200 || code >= 300 {
		g.errors[i]++
		if code >= 500 || code == 429 {
			g.until[i] = time.Now().Add(20 * time.Second)
		}
		return
	}
	g.success[i]++
	if a.wiki {
		g.wiOK++
	}
	if retry {
		g.recovered++
	}
}
func (g *gate) forward(w http.ResponseWriter, r *http.Request) {
	req, _ := http.NewRequestWithContext(r.Context(), "GET", g.upstream+"/v1/models", nil)
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	resp, e := g.c.Do(req)
	if e != nil {
		reject(w, 502)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}
func (s *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
		s.forward(w, r)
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

	if r.URL.Path != "/v1/chat/completions" {
		job.safe = false
	}
	for turn := 0; turn < 2; turn++ {
		if r.Context().Err() != nil {
			return
		}
		avoid := job.selected
		i := s.pick(r.Context(), job, avoid)
		if i < 0 {
			return
		}
		b, err := adapt(data, job)
		if err != nil {
			s.finish(job, 400, false, false, false)
			reject(w, 400)
			return
		}
		req, _ := http.NewRequestWithContext(r.Context(), "POST", s.upstream+r.URL.Path, bytes.NewReader(b))
		for _, k := range []string{"Authorization", "Content-Type", "Accept"} {
			if x := r.Header.Get(k); x != "" {
				req.Header.Set(k, x)
			}
		}
		resp, err := s.c.Do(req)
		if err != nil {
			s.finish(job, 502, false, false, false)
			if r.Context().Err() == nil {
				reject(w, 502)
			}
			return
		}
		body := io.Reader(resp.Body)
		empty, unchecked := false, false
		if job.safe && resp.StatusCode == 200 && resp.Header.Get("Content-Encoding") == "" {
			var single bool
			body, empty, unchecked, single = examine(resp.Body, job.stream, job.punctuation && turn == 0)
			if single {
				s.mu.Lock()
				s.punct++
				s.mu.Unlock()
			}
		}
		if !empty && job.safe && job.stream && job.concise && resp.StatusCode == 200 && resp.Header.Get("Content-Encoding") == "" && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			var changed bool
			body, changed = separate(body)
			if changed {
				s.mu.Lock()
				s.separated++
				s.mu.Unlock()
			}
		}
		if empty {
			resp.Body.Close()
			s.finish(job, 200, true, false, false)
			if turn == 0 && r.Context().Err() == nil {
				s.mu.Lock()
				s.retry++
				s.mu.Unlock()
				continue
			}
			s.mu.Lock()
			s.unresolved++
			s.mu.Unlock()
			if r.Context().Err() == nil {
				reject(w, 502)
			}
			return
		}
		for _, k := range []string{"Content-Type", "Retry-After", "X-Request-Id", "Content-Encoding"} {
			if x := resp.Header.Get(k); x != "" {
				w.Header().Set(k, x)
			}
		}
		w.Header().Set("X-WK-Backend", names[i])
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(resp.StatusCode)
		var out io.Writer = w
		report := &streamWriter{ResponseWriter: w}
		if job.stream {
			out = report
		}
		_, err = io.Copy(out, body)
		resp.Body.Close()
		code := resp.StatusCode
		if err != nil {
			code = 499
			if report.stop && resp.StatusCode == 200 {
				code = 498
			}
		}
		s.finish(job, code, false, turn > 0, unchecked)
		return
	}
}

type streamWriter struct {
	http.ResponseWriter
	tail []byte
	stop bool
}

func (w *streamWriter) Write(p []byte) (int, error) {
	n, e := w.ResponseWriter.Write(p)
	w.track(p[:n])
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
	return n, e
}
func main() {
	if len(os.Args) > 1 && os.Args[1] == "health" {
		c := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{}}
		r, e := c.Get("http://127.0.0.1:8787/health")
		if e != nil || r.StatusCode != 200 {
			os.Exit(1)
		}
		defer r.Body.Close()
		io.Copy(os.Stdout, r.Body)
		return
	}
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: 4 * time.Second}).DialContext, MaxIdleConnsPerHost: 12, IdleConnTimeout: 35 * time.Second, ResponseHeaderTimeout: 23 * time.Minute, DisableCompression: true}
	svc := newGate(target, &http.Client{Transport: tr, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }})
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
