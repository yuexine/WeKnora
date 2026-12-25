package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Tencent/WeKnora/extensions/document-parser/internal/config"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// A single admission queue per process. The two bounded body slots are
// independent of admission. Neither a health check nor a poll uses them.
type gate struct {
	serial chan struct{}
	busy   chan struct{}
	wake   chan struct{}
	limit  func(context.Context) int
	tick   time.Duration
}

func newGate(f func(context.Context) int, tick time.Duration) *gate {
	return &gate{serial: make(chan struct{}, 1), busy: make(chan struct{}, 2), wake: make(chan struct{}, 1), limit: f, tick: tick}
}
func (g *gate) enter(ctx context.Context) (func(), bool) {
	t := time.Now()
	select {
	case g.serial <- struct{}{}:
	case <-ctx.Done():
		return nil, false
	}
	defer func() { <-g.serial }()
	prev := -1
	for ctx.Err() == nil {
		capNow := g.limit(ctx)
		if ctx.Err() != nil {
			break
		}
		if capNow >= 1 && capNow <= cap(g.busy) && len(g.busy) < capNow {
			g.busy <- struct{}{}
			log.Printf("admit limit=%d active=%d wait_ms=%d", capNow, len(g.busy), time.Since(t).Milliseconds())
			return func() {
				<-g.busy
				// Re-evaluate both limits promptly when a local request completes.
				// Never turn a notification into an unconditional admission.
				select {
				case g.wake <- struct{}{}:
				default:
				}
			}, true
		}
		if prev != capNow {
			log.Printf("queue limit=%d active=%d", capNow, len(g.busy))
			prev = capNow
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-g.wake:
		case <-time.After(g.tick):
		}
	}
	return nil, false
}

func readLimit(path string, now time.Time) int {
	b, e := os.ReadFile(path)
	if e != nil || len(b) > 64 {
		return 0
	}
	var ts int64
	var n int
	if _, err := fmt.Sscanf(string(b), "%d %d", &ts, &n); err != nil || string(b) != fmt.Sprintf("%d %d\n", ts, n) || n < 0 || n > 2 || ts > now.UnixMilli() || now.UnixMilli()-ts > 1500 {
		return 0
	}
	return n
}
func localLimit(context.Context) int { return readLimit("/run/wk-ocr-load/state", time.Now()) }

// Queue on WeKnora before uploading, without reserving a shared inference slot.
func remoteLimit(base, dir string, c *http.Client) func(context.Context) int {
	return func(ctx context.Context) int {
		key, e := os.ReadFile(dir + "/key")
		if e != nil || len(key) < 16 {
			return 0
		}
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		r, e := http.NewRequestWithContext(ctx, http.MethodHead, base+ocrAPI, nil)
		if e != nil {
			return 0
		}
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(key)))
		resp, e := c.Do(r)
		if e != nil {
			return 0
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, io.LimitReader(resp.Body, 128))
		n := 0
		switch {
		case resp.StatusCode == http.StatusMethodNotAllowed && resp.Header.Get("Allow") == "POST":
			// Signed-in legacy gateway: one upload only. The native server still
			// checks the live signal immediately before dispatch in this mode.
			n = 1
		case resp.StatusCode == http.StatusNoContent:
			n, _ = strconv.Atoi(resp.Header.Get("X-OCR-Limit"))
		default:
			return 0
		}
		if n < 0 || n > 2 {
			return 0
		}
		if n == 0 {
			return 0
		}
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/gateway/quota", nil)
		if e != nil {
			return 0
		}
		req.Header.Set("Authorization", r.Header.Get("Authorization"))
		q, e := c.Do(req)
		if e != nil {
			return 0
		}
		defer q.Body.Close()
		if q.StatusCode != 200 {
			return 0
		}
		return quotaLimit(q.Body, n)
	}
}

// Count OCR already admitted by this connector only once. Reserve the Qwen
// lane when idle. An active Qwen request is already included in total.
func quotaLimit(body io.Reader, capNow int) int {
	type item struct {
		Concurrent struct {
			Limit   int
			Running *int
		}
	}
	var s struct {
		Total  item
		Models map[string]item
	}
	if json.NewDecoder(io.LimitReader(body, 128<<10)).Decode(&s) != nil {
		return 0
	}
	t := s.Total.Concurrent
	q := s.Models[config.Value("WK_MODEL_QWEN", "qwen")].Concurrent.Running
	o := s.Models[modelID].Concurrent.Running
	if t.Running == nil || o == nil || q == nil || *o < 0 || *q < 0 || *t.Running < *o+*q || t.Limit < 1 || t.Limit > 64 || *t.Running > t.Limit {
		return 0
	}
	budget := t.Limit - *t.Running + *o
	if *q == 0 {
		budget--
	}
	return max(0, min(capNow, budget))
}
