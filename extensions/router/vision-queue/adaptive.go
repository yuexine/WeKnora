package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"
)

const (
	maxParallel  = 4
	probeEvery   = 2 * time.Second
	staleAfter   = 6 * time.Second
	rampInterval = 15 * time.Second
	coolPeriod   = 45 * time.Second
	slowCall     = 60 * time.Second
)

// Fields are guarded by gate.mu. A zero policy preserves single-file dispatch
// in tests and on startup, before a valid response from the gateway.
type adaptive struct {
	maximum, target, allowance                                 int
	successes, slow, probes, probeErrors, decreases, increases int
	probeBusy                                                  bool
	nextProbe, lastOK, nextRise                                time.Time
	signal                                                     string
}

func configuredMax() (int, error) {
	v, ok := os.LookupEnv("WKQ_MAX_CONCURRENCY")
	if !ok {
		return maxParallel, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > maxParallel {
		return 0, errors.New("invalid WKQ_MAX_CONCURRENCY")
	}
	return n, nil
}

func (g *gate) enable(cap int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ctrl = adaptive{maximum: cap, target: 1, allowance: 1, signal: "startup"}
}

func (a *adaptive) limit(now time.Time) int {
	if a.maximum == 0 || a.lastOK.IsZero() || now.Sub(a.lastOK) > staleAfter {
		return 1
	}
	return min(a.maximum, a.target, a.allowance)
}

// A capacity reduction only changes future admissions. In-flight streams and
// their existing retry budgets are left intact.
func (a *adaptive) reduce(now time.Time, cause string) {
	if a.maximum == 0 {
		return
	}
	if a.target > 1 {
		a.decreases++
	}
	a.target = max(1, a.target/2)
	a.successes, a.slow = 0, 0
	a.nextRise = now.Add(coolPeriod)
	a.signal = cause
}

func (g *gate) feedback(code int, elapsed time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	a := &g.ctrl
	if a.maximum == 0 {
		return
	}
	switch {
	case code == 429:
		a.reduce(now, "limited")
	case code >= 500 || code == 0:
		a.reduce(now, "upstream_error")
	case code >= 200 && code < 300:
		if elapsed >= slowCall {
			a.slow++
			a.successes = 0
			if a.slow >= 2 {
				a.reduce(now, "slow")
			}
		} else {
			a.slow = 0
			if g.inFlight >= a.target && a.limit(now) >= a.target {
				a.successes++
			}
		}
	}
	g.schedule(now)
}

// Limit is null only when the gateway does not impose an additional model cap.
// Reject incomplete snapshots instead of interpreting a missing field as spare.
type counters struct {
	Limit     json.RawMessage `json:"limit"`
	Running   *int            `json:"running"`
	Remaining json.RawMessage `json:"remaining"`
}
type bucket struct {
	Concurrent counters `json:"concurrent"`
}
type gatewaySnapshot struct {
	Status string            `json:"status"`
	Total  bucket            `json:"total"`
	Models map[string]bucket `json:"models"`
}

func (c counters) free(modelScope bool) (int, bool) {
	if c.Running == nil || *c.Running < 0 || *c.Running > 64 {
		return 0, false
	}
	if string(c.Limit) == "null" {
		return maxParallel, modelScope && string(c.Remaining) == "null"
	}
	var limit, remaining int
	if json.Unmarshal(c.Limit, &limit) != nil || limit < 1 || limit > 64 || modelScope && limit > 32 ||
		string(c.Remaining) == "null" || json.Unmarshal(c.Remaining, &remaining) != nil ||
		remaining != max(0, limit-*c.Running) {
		return 0, false
	}
	return limit - *c.Running, true
}
func (q gatewaySnapshot) room(local int) (int, bool) {
	t, m := q.Total.Concurrent, q.Models[model].Concurrent
	total, ok := t.free(false)
	byModel, valid := m.free(true)
	if !ok || !valid || q.Status != "active" || *m.Running > *t.Running {
		return 0, false
	}
	// Charge other callers of the same application to the available capacity.
	// Keep one slot for non-image demand when there is room for more than one.
	own := min(*m.Running, local)
	room := total + own
	if room > 1 {
		room--
	}
	return max(0, min(maxParallel, room, byModel+own)), true
}

func readQuota(ctx context.Context, tr http.RoundTripper, uri, bearer string) (gatewaySnapshot, bool) {
	var q gatewaySnapshot
	req, err := http.NewRequestWithContext(ctx, "GET", uri, nil)
	if err != nil {
		return q, false
	}
	req.Header.Set("Authorization", bearer)
	req.Header.Set("User-Agent", "wk-qwen-queue/2")
	resp, err := tr.RoundTrip(req) // fixed endpoint, no redirect or inference retry
	if err != nil {
		return q, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return q, false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil || len(data) > 65536 || json.Unmarshal(data, &q) != nil {
		return q, false
	}
	return q, true
}

func (g *gate) updateRoom(now time.Time, room int, valid bool) {
	a := &g.ctrl
	a.probes++
	if !valid {
		a.probeErrors++
		if a.target > 1 {
			a.decreases++
		}
		a.target, a.allowance, a.successes = 1, 1, 0
		a.lastOK = time.Time{}
		a.signal = "quota_unavailable"
		if a.nextRise.Before(now.Add(rampInterval)) {
			a.nextRise = now.Add(rampInterval)
		}
	} else {
		if !a.lastOK.IsZero() && now.Sub(a.lastOK) > staleAfter {
			a.target, a.successes, a.slow = 1, 0, 0
			a.signal = "fresh_start"
		}
		a.lastOK = now
		a.allowance = room
		if room < a.target {
			if a.target > 1 {
				a.decreases++
			}
			a.target = max(1, room)
			a.signal = "quota_pressure"
			if a.nextRise.Before(now.Add(rampInterval)) {
				a.nextRise = now.Add(rampInterval)
			}
			a.successes = 0
		}
	}
	g.schedule(now)
}

// Each live request may nominate a probe. Only one runs at a time across
// the process. Credentials live no longer than the associated HTTP request.
func (s *service) monitor(ctx context.Context, bearer string) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		g := s.gate
		now := time.Now()
		g.mu.Lock()
		a := &g.ctrl
		if !a.probeBusy && !now.Before(a.nextProbe) {
			a.probeBusy = true
			a.nextProbe = now.Add(probeEvery)
			before := g.inFlight
			g.mu.Unlock()
			probe, stop := context.WithTimeout(ctx, 850*time.Millisecond)
			q, ok := readQuota(probe, s.quotaTransport, s.quotaURL, bearer)
			stop()
			g.mu.Lock()
			a.probeBusy = false
			if ctx.Err() == nil || ok {
				room, valid := q.room(min(before, g.inFlight))
				g.updateRoom(time.Now(), room, ok && valid)
			} else {
				a.nextProbe = time.Now().Add(probeEvery)
			}
		}
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
