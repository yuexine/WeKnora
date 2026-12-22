package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const batch = `{"model":"qwen","messages":[{"content":"test"}]}`
const stream = `{"model":"qwen","stream":true}`
const busy = `{"error":{"type":"gateway_error","message":"Inference queue full","code":429}}`

func fast(_ string, _ int, _ time.Time) time.Duration { return time.Millisecond }
func backend(t *testing.T, h http.HandlerFunc) *service {
	b := httptest.NewServer(h)
	t.Cleanup(b.Close)
	return newService(b.URL, b.Client().Transport, fast)
}
func run(s *service, body string, ctx context.Context) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer sk-fixture")
	r.Header.Set("X-Extra", "ignored")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}
func TestSingleSlot(t *testing.T) {
	var in, n atomic.Int64
	s := backend(t, func(w http.ResponseWriter, r *http.Request) {
		if in.Add(1) != 1 {
			t.Error("overlap")
		}
		defer in.Add(-1)
		n.Add(1)
		time.Sleep(5 * time.Millisecond)
		fmt.Fprint(w, "ok")
	})
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if run(s, batch, context.Background()).Body.String() != "ok" {
				t.Error("missing")
			}
		}()
	}
	wg.Wait()
	if n.Load() != 12 || s.queued.Load() == 0 || s.n != 0 || s.in[0] != 0 {
		t.Fatal(s.snapshot())
	}
	t.Log(s.snapshot())
}
func TestReplayAndStream(t *testing.T) {
	var n atomic.Int64
	s := backend(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if string(raw) != stream || r.Header.Get("Authorization") != "Bearer sk-fixture" || r.Header.Get("X-Extra") != "" || r.URL.Path != "/v1/chat/completions" {
			t.Error("forwarding")
		}
		if n.Add(1) <= 2 {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(429)
			fmt.Fprint(w, busy)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: token\n\n")
		w.(http.Flusher).Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	w := run(s, stream, context.Background())
	if w.Code != 200 || w.Body.String() != "data: token\n\ndata: [DONE]\n\n" || !w.Flushed || n.Load() != 3 || s.recovered.Load() != 1 || s.retried.Load() != 2 {
		t.Fatal(w.Code, s.snapshot())
	}
	t.Log(s.snapshot())
}
func TestNoUnsafeReplay(t *testing.T) {
	for _, x := range []struct {
		code       int
		raw, after string
		attempts   int
	}{
		{401, busy, "", 1}, {403, busy, "", 1}, {500, busy, "", 1}, {429, `{"error":{"type":"gateway_error","message":"Key limit reached"}}`, "", 1}, {429, "other", "", 1}, {429, strings.Repeat("a", 10000), "", 1}, {429, busy, "", 5}, {200, "partial", "", 1}, {429, busy, "3600", 1},
	} {
		var n atomic.Int64
		s := backend(t, func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			w.Header().Set("Retry-After", x.after)
			w.WriteHeader(x.code)
			fmt.Fprint(w, x.raw)
		})
		if x.after != "" {
			s.proxy.Transport = retryTransport{s.proxy.Transport.(retryTransport).base, s.gate, delay}
		}
		w := run(s, batch, context.Background())
		if int(n.Load()) != x.attempts || w.Code != x.code || w.Body.String() != x.raw {
			t.Fatal(x.code, n.Load(), s.snapshot())
		}
	}
}
func TestNoReplayAfterDisconnect(t *testing.T) {
	var n atomic.Int64
	s := backend(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
	})
	w := run(s, stream, context.Background())
	if n.Load() != 1 || w.Code != 502 {
		t.Fatal(n.Load(), w.Code)
	}
}
func TestBackoff(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, x := range []struct {
		h    string
		i, n int
	}{{"3", 0, 3}, {"3", 3, 8}, {"", 2, 4}, {"oops", 1, 2}, {now.Add(13 * time.Second).Format(http.TimeFormat), 1, 13}} {
		d := delay(x.h, x.i, now) - time.Duration(x.n)*time.Second
		if d < 0 || d >= 500*time.Millisecond {
			t.Fatal(x, d)
		}
	}
}
func TestAbortBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var n atomic.Int64
	s := backend(t, func(w http.ResponseWriter, r *http.Request) { n.Add(1); w.WriteHeader(429); fmt.Fprint(w, busy) })
	s.proxy.Transport = retryTransport{s.proxy.Transport.(retryTransport).base, s.gate, func(string, int, time.Time) time.Duration { cancel(); return time.Second }}
	run(s, batch, ctx)
	if n.Load() != 1 || s.in[0] != 0 || s.n != 0 {
		t.Fatal(s.snapshot())
	}
}
func TestQueueLimitsCancellationAndTimeout(t *testing.T) {
	s := backend(t, func(w http.ResponseWriter, r *http.Request) { t.Error("must not forward") })
	held, _ := classify([]byte(batch))
	if s.enter(context.Background(), held) != nil {
		t.Fatal()
	}
	s.queueTimeout = 10 * time.Millisecond
	if run(s, batch, context.Background()).Code != 429 || s.expired.Load() != 1 {
		t.Error("deadline")
	}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	run(s, batch, ctx)
	if s.canceled.Load() != 1 || len(s.wait) != 0 {
		t.Error("cancel")
	}
	s.leave(held)
	if run(s, `{"model":"missing"}`, context.Background()).Code != 400 {
		t.Error("scope")
	}
	if !s.reserve(maxBytes) || run(s, batch, context.Background()).Code != 429 {
		t.Error("size")
	}
	s.free(maxBytes)
}
func TestPriority(t *testing.T) {
	g := &gate{}
	for _, v := range []bool{false, true, true, true, true} {
		g.wait = append(g.wait, &job{pin: qwen, ready: make(chan struct{}), stream: v, start: time.Now()})
	}
	orig := append([]*job{}, g.wait...)
	for _, i := range []int{1, 2, 3, 0, 4} {
		g.in[0] = 0
		g.schedule()
		select {
		case <-orig[i].ready:
		default:
			t.Fatal(i)
		}
	}
}

// HTTP front end + TLS fake gateway. Reproduce a single worker burst of 32 pages.
func TestFullBatch(t *testing.T) {
	var active, peak atomic.Int64
	var mu sync.Mutex
	seen := map[string]int{}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := active.Add(1)
		defer active.Add(-1)
		if count > peak.Load() {
			peak.Store(count)
		}
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		mu.Lock()
		seen[body]++
		n := seen[body]
		mu.Unlock()
		if strings.Contains(body, `"retry":true`) && n == 1 {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(429)
			fmt.Fprint(w, busy)
			return
		}
		time.Sleep(time.Millisecond)
		fmt.Fprint(w, body)
	}))
	defer upstream.Close()
	svc := newService(upstream.URL, upstream.Client().Transport, func(v string, i int, now time.Time) time.Duration {
		if delay(v, i, now) < 3*time.Second {
			t.Error("retry-after lost")
		}
		return time.Millisecond
	})
	front := httptest.NewServer(svc)
	defer front.Close()
	var wg sync.WaitGroup
	pool := make(chan struct{}, 8)
	for i := 0; i < 32; i++ {
		pool <- struct{}{}
		wg.Add(1)
		go func(id int) {
			defer func() { <-pool; wg.Done() }()
			b := fmt.Sprintf(`{"model":"%s","page":%d,"retry":%t}`, model, id, id%4 == 0)
			r, err := http.NewRequest("POST", front.URL+"/v1/chat/completions", strings.NewReader(b))
			if err != nil {
				t.Error(err)
				return
			}
			r.Header.Set("Authorization", "Bearer sk-fixture")
			r.Header.Set("Content-Type", "application/json")
			resp, err := front.Client().Do(r)
			if err != nil {
				t.Error(err)
				return
			}
			data, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != 200 || string(data) != b {
				t.Error("lost page", id)
			}
		}(i)
	}
	wg.Wait()
	if svc.ok.Load() != 32 || svc.retried.Load() != 8 || svc.recovered.Load() != 8 || peak.Load() != 1 {
		t.Fatal(svc.snapshot())
	}
	t.Log("peak", peak.Load(), svc.snapshot())
}

func TestEight(t *testing.T) {
	full := make(chan struct{})
	var n atomic.Int64
	s := backend(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 8 {
			close(full)
		}
		select {
		case <-full:
		case <-time.After(3 * time.Second):
			t.Error("slot not reached")
		}
		fmt.Fprint(w, "ok")
	})
	var wg sync.WaitGroup
	for k := 0; k < 8; k++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if run(s, `{"model":"wk-auto","stream":true,"messages":[{"role":"user","content":"test"}]}`, context.Background()).Code != 200 {
				t.Error("call")
			}
		}()
	}
	wg.Wait()
	if s.peak != [3]int{1, 2, 5} || s.n != 0 || s.highActive != 8 {
		t.Fatal(s.snapshot())
	}
	t.Log(s.snapshot())
}
func TestPinnedAndTools(t *testing.T) {
	s := backend(t, func(w http.ResponseWriter, r *http.Request) { b, _ := io.ReadAll(r.Body); w.Write(b) })
	for i, m := range names {
		b := fmt.Sprintf(`{"model":"%s","stream":true}`, m)
		if run(s, b, context.Background()).Body.String() != b || s.requests[i] != 1 {
			t.Error(m)
		}
	}
	media := `{"model":"wk-auto","messages":[{"content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,a"}}]}]}`
	if !strings.Contains(run(s, media, context.Background()).Body.String(), model) {
		t.Fatal("image")
	}
	held, _ := classify([]byte(batch))
	if s.enter(context.Background(), held) != nil {
		t.Fatal()
	}
	prompt := `{"model":"wk-auto","tools":[{"type":"function"}],"messages":[{"role":"user","content":"tool"}`
	a := run(s, prompt+`]}`, context.Background())
	s.leave(held)
	b := run(s, prompt+`,{"role":"tool","content":"success"}]}`, context.Background())
	if a.Header().Get("X-WK-Backend") != names[deep] || a.Header().Get("X-WK-Backend") != b.Header().Get("X-WK-Backend") {
		t.Fatal(a.Body, b.Body)
	}
}
func TestDown(t *testing.T) {
	s := backend(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), model) {
			http.Error(w, "failed", 503)
			return
		}
		fmt.Fprint(w, "ok")
	})
	input := `{"model":"wk-auto","messages":[{"role":"user","content":"test"}]}`
	if run(s, input, context.Background()).Code != 503 || run(s, input, context.Background()).Code != 200 || s.requests[0] != 1 {
		t.Fatal(s.snapshot())
	}
}

func TestShortConcurrencyRejection(t *testing.T) {
	var n atomic.Int64
	s := backend(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(429)
			fmt.Fprint(w, `{"error":{"type":"gateway_error","message":"Key limit reached"}}`)
			return
		}
		fmt.Fprint(w, "done")
	})
	w := run(s, stream, context.Background())
	if w.Body.String() != "done" || s.recovered.Load() != 1 || n.Load() != 2 {
		t.Fatal(s.snapshot())
	}
}

func TestBackgroundWorker(t *testing.T) {
	s := backend(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") })
	s.qbusy.Store(true)
	if run(s, `{"model":"wk-auto","messages":[{"role":"user","content":"hi"}]}`, context.Background()).Header().Get("X-WK-Backend") != names[deep] {
		t.Fatal("text delayed")
	}
	if run(s, `{"model":"wk-auto","messages":[{"role":"user","content":[{"type":"image_url"}]}]}`, context.Background()).Header().Get("X-WK-Backend") != model {
		t.Fatal("media moved")
	}
}

func TestOCRNeverBlocksText(t *testing.T) {
	s := backend(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") })
	s.qbusy.Store(true)
	for i := 0; i < 7; i++ {
		a, _ := classify([]byte(`{"model":"wk-auto"}`))
		if s.enter(context.Background(), a) != nil || a.selected == qwen {
			t.Fatal("wrong backend")
		}
	}
	last, _ := classify([]byte(`{"model":"wk-auto"}`))
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer stop()
	if s.enter(ctx, last) == nil {
		t.Fatal("text sent to busy OCR queue")
	}
}

func TestSharedCap(t *testing.T) {
	s := backend(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") })
	for _, loads := range [][3]int{{0, 3, 4}, {0, 2, 5}, {1, 2, 5}, {1, 3, 4}} {
		s.in = loads
		for _, m := range []int{glm, deep} {
			if s.candidate(&job{pin: m}) != -1 {
				t.Fatal("pinned excess", loads)
			}
		}
		for _, cool := range []bool{true, false} {
			for k := range s.until {
				s.until[k] = time.Now().Add(-time.Second)
				if cool {
					s.until[k] = time.Now().Add(time.Minute)
				}
			}
			if v := s.candidate(&job{pin: -1, auto: true}); v != -loads[0] {
				t.Fatal("bad spill", loads, v)
			}
		}
	}
	s.in = [3]int{1, 2, 4}
	if s.candidate(&job{pin: glm}) != glm || s.candidate(&job{pin: deep}) != deep {
		t.Fatal("lost flexible slot")
	}
}
