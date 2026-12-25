package main

import (
	"context"
	"encoding/json"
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

const ample = `{"status":"active","total":{"concurrent":{"running":5,"limit":30,"remaining":25}},"models":{"qwen":{"concurrent":{"running":1,"limit":null,"remaining":null}}}}`

func TestQuotaValidation(t *testing.T) {
	for _, tc := range []struct {
		a, b        string
		local, room int
		ok          bool
	}{
		{"", "", 1, 4, true},
		{`"running":5,"limit":30,"remaining":25`, `"running":30,"limit":30,"remaining":0`, 0, 0, true},
		{`"running":5,"limit":30,"remaining":25`, `"running":28,"limit":30,"remaining":2`, 1, 2, true},
		{`"limit":null,"remaining":null`, `"limit":2,"remaining":1`, 1, 2, true},
		{`"limit":null,"remaining":null`, `"limit":1,"remaining":0`, 0, 0, true},
		{"active", "disabled", 1, 0, false},
		{"30", "18", 1, 0, false},
		{"null", "-1", 1, 0, false},
		{"qwen", "qwen4", 1, 0, false},
		{"running", "bad", 1, 0, false},
		{"null", "", 1, 0, false},
	} {
		var q gatewaySnapshot
		s := strings.ReplaceAll(ample, tc.a, tc.b)
		if json.Unmarshal([]byte(s), &q) != nil && tc.ok {
			t.Fatal(s)
		}
		n, ok := q.room(tc.local)
		if n != tc.room || ok != tc.ok {
			t.Fatal(tc, n, ok)
		}
	}
}
func TestAdaptiveRampAndDrain(t *testing.T) {
	g := new(gate)
	g.enable(4)
	now := time.Now()
	for i := 0; i < 8; i++ {
		g.wait = append(g.wait, &waiter{ready: make(chan struct{})})
	}
	g.schedule(now)
	if g.inFlight != 1 {
		t.Fatal("must start at one")
	}
	g.updateRoom(now, 4, true)
	if g.inFlight != 2 {
		t.Fatal("first step")
	}
	for level := 3; level <= 4; level++ {
		for i := 0; i < 4; i++ {
			g.feedback(200, time.Second)
		}
		if g.inFlight != level-1 {
			t.Fatal("ramped too quickly")
		}
		g.ctrl.nextRise = time.Now().Add(-time.Second)
		g.schedule(time.Now())
		if g.inFlight != level {
			t.Fatal(level, g.snapshot())
		}
	}
	g.feedback(429, 0)
	if g.ctrl.target != 2 || g.inFlight != 4 {
		t.Fatal("incorrect shrink", g.snapshot())
	}
	g.leave()
	g.leave()
	if g.inFlight != 2 || len(g.wait) != 4 {
		t.Fatal("shrink should drain only")
	}
	for i := 0; i < 10; i++ {
		g.feedback(200, 0)
	}
	if g.ctrl.target != 2 {
		t.Fatal("must cool down")
	}
	g.feedback(200, 65*time.Second)
	g.feedback(200, 67*time.Second)
	if g.ctrl.target != 1 {
		t.Fatal("slow feedback")
	}
	g.updateRoom(time.Now(), 0, true)
	g.leave()
	g.leave()
	if g.inFlight != 0 {
		t.Fatal("no releases through closed gate")
	}
	g.updateRoom(time.Now(), 0, false)
	if g.inFlight != 1 || g.ctrl.probeErrors != 1 {
		t.Fatal("bounded fallback")
	}
	for g.inFlight > 0 {
		g.leave()
	}
	t.Log(g.snapshot())
}
func TestCapacityReturns(t *testing.T) {
	g := new(gate)
	g.enable(4)
	g.updateRoom(time.Now(), 0, true)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- g.enter(ctx, true) }()
	for i := 0; i < 100 && g.snapshot()["waiting"].(int) == 0; i++ {
		time.Sleep(time.Millisecond)
	}
	if g.snapshot()["inflight"] != 0 || g.snapshot()["waiting"] != 1 {
		t.Fatal(g.snapshot())
	}
	g.mu.Lock()
	g.updateRoom(time.Now(), 3, true)
	g.mu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	g.leave()
	g.ctrl.target = 4
	if g.ctrl.limit(time.Now().Add(7*time.Second)) != 1 {
		t.Fatal("stale")
	}
	g.feedback(502, 0)
	if g.ctrl.target != 2 {
		t.Fatal("502")
	}
}
func TestAdaptiveRequests(t *testing.T) {
	var calls, probes, active, peak atomic.Int64
	s := backend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-fixture" {
			t.Error("bearer")
		}
		if r.Method == "GET" {
			if r.URL.Path != "/v1/gateway/quota" || r.ContentLength != 0 {
				t.Error("unexpected probe")
			}
			probes.Add(1)
			io.WriteString(w, ample)
			return
		}
		calls.Add(1)
		n := active.Add(1)
		defer active.Add(-1)
		for prior := peak.Load(); n > prior && !peak.CompareAndSwap(prior, n); prior = peak.Load() {
		}
		time.Sleep(25 * time.Millisecond)
		io.WriteString(w, "ok")
	})
	s.enable(4)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if run(s, batch, context.Background()).Body.String() != "ok" {
				t.Error("lost response")
			}
		}()
	}
	wg.Wait()
	if peak.Load() != 2 || calls.Load() != 16 || probes.Load() != 1 || s.snapshot()["outstanding"] != 0 {
		t.Fatal(s.snapshot())
	}
	t.Log(s.snapshot())
}
func TestNoQuotaRedirect(t *testing.T) {
	var hits atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer other.Close()
	fake := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, 307) }))
	defer fake.Close()
	if _, ok := readQuota(context.Background(), fake.Client().Transport, fake.URL, "Bearer sk-fixture"); ok || hits.Load() != 0 {
		t.Fatal("unexpected redirect")
	}
}
func TestAdaptiveCancellation(t *testing.T) {
	g := new(gate)
	g.enable(4)
	g.updateRoom(time.Now(), 4, true)
	g.ctrl.target = 4
	var wg sync.WaitGroup
	for i := range 180 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i%6)*time.Millisecond)
			defer cancel()
			if g.enter(ctx, false) == nil {
				time.Sleep(time.Millisecond)
				g.leave()
			}
		}(i)
	}
	wg.Wait()
	if g.inFlight != 0 || len(g.wait) > 0 || g.peak > 4 {
		t.Fatal(g.snapshot())
	}
}
func TestMaxConfig(t *testing.T) {
	for _, i := range []int{0, 1, 2, 3, 4, 5} {
		t.Setenv("WKQ_MAX_CONCURRENCY", fmt.Sprint(i))
		n, err := configuredMax()
		if i > 0 && i <= 4 {
			if err != nil || n != i {
				t.Fatal(i)
			}
		} else if err == nil {
			t.Fatal(i)
		}
	}
}

// Inject a full upstream, then verify a burst drains under the reduced cap
// without dropping an accepted request or multiplying successful responses.
func TestLiveAdmissionPressure(t *testing.T) {
	var current, refused, accepted, peak atomic.Int64
	congested := make(chan struct{})
	release := make(chan struct{})
	var releaseAll sync.Once
	svc := backend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			io.WriteString(w, ample)
			return
		}
		count := current.Add(1)
		defer current.Add(-1)
		for prior := peak.Load(); count > prior && !peak.CompareAndSwap(prior, count); prior = peak.Load() {
		}
		if count == 4 && refused.CompareAndSwap(0, 1) {
			close(congested)
			w.WriteHeader(429)
			io.WriteString(w, busy)
			return
		}
		<-release
		accepted.Add(1)
		time.Sleep(4 * time.Millisecond)
		io.WriteString(w, "success")
	})
	defer releaseAll.Do(func() { close(release) })
	svc.enable(4)
	svc.ctrl.target = 4
	svc.ctrl.allowance = 4
	svc.ctrl.lastOK = time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := run(svc, batch, context.Background())
			if w.Code != 200 || w.Body.String() != "success" {
				t.Error("batch failure")
			}
		}()
	}
	select {
	case <-congested:
	case <-time.After(3 * time.Second):
		t.Fatal("did not hit cap")
	}
	for i := 0; i < 1000 && svc.snapshot()["limit"] != 2; i++ {
		time.Sleep(time.Millisecond)
	}
	if svc.snapshot()["limit"] != 2 {
		t.Fatal(svc.snapshot())
	}
	releaseAll.Do(func() { close(release) })
	wg.Wait()
	h := svc.snapshot()
	if accepted.Load() != 12 || peak.Load() != 4 || h["limit"] != 2 || svc.retried.Load() != 1 || svc.recovered.Load() != 1 || h["inflight"] != 0 || h["outstanding"] != 0 {
		t.Fatal(h)
	}
	t.Log(h)
}
