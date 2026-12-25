package main

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mix struct {
	n, success, retries, denied int
	tt                          int64
	p95, shortP95               float64
}

func experiment(t *testing.T, fair bool) mix {
	var want atomic.Bool
	var short atomic.Int64
	g := &gate{}
	if fair {
		g.shortDemand = func() bool { return want.Load() && 8+g.in[glm]+g.in[deep]+g.in[qwen] >= 15 }
	}
	ctx, stop := context.WithTimeout(context.Background(), 9*time.Second)
	defer stop()
	var wg sync.WaitGroup
	var ok, limited atomic.Int64
	var starts sync.WaitGroup
	starts.Add(8)
	begin := time.Now()
	for k, i := range []int{qwen, glm, glm, glm, deep, deep, deep, deep} {
		wg.Add(1)
		go func(k, i int) {
			defer wg.Done()
			for n := 0; n < 160; n++ {
				w := &job{pin: i, selected: -1, start: time.Now(), ready: make(chan struct{})}
				if g.enter(ctx, w) != nil {
					t.Error("queue leak")
					return
				}
				if n == 0 {
					starts.Done()
				}
				// A simulated external key checks combined occupancy.
				g.mu.Lock()
				full := 8+g.in[0]+g.in[1]+g.in[2]+int(short.Load()) > 16
				g.mu.Unlock()
				if full {
					limited.Add(1)
				}
				time.Sleep(time.Duration(16+k%3) * time.Millisecond)
				if !full {
					ok.Add(1)
				}
				g.leave(w)
			}
		}(k, i)
	}
	starts.Wait()
	var out mix
	var lat, delay []int64
	for k := 0; k < 21; k++ {
		time.Sleep(74 * time.Millisecond)
		want.Store(true)
		start := time.Now()
		got := false
		out.n++
		for n := 0; n < 4; n++ {
			g.mu.Lock()
			if 8+g.in[glm]+g.in[deep]+g.in[qwen] < 16 {
				short.Store(1)
				got = true
			}
			g.mu.Unlock()
			if got {
				break
			}
			if n < 3 {
				time.Sleep(10 * time.Millisecond)
				out.retries++
			}
		}
		if got {
			time.Sleep(3 * time.Millisecond)
			short.Store(0)
			out.success++
			delay = append(delay, time.Since(start).Microseconds())
		} else {
			out.denied++
		}
		want.Store(false)
		// Exercise idle-to-busy transitions. The stock scheduler wakes
		// on completions or its 80 ms timer, no explicit signal to it.
	}
	wg.Wait()
	duration := time.Since(begin)
	out.tt = ok.Load()
	if len(delay) > 0 {
		sort.Slice(delay, func(i, j int) bool { return delay[i] < delay[j] })
		out.shortP95 = float64(delay[(len(delay)*95+99)/100-1]) / 1000
	}
	// Dedicated interactive bypass measurement, same fixed synthetic service time.
	for j := 0; j < 50; j++ {
		testGate := &gate{in: [3]int{1, 2, 4}}
		if fair {
			testGate.shortDemand = func() bool { return true }
		}
		w := &job{stream: true, pin: deep, selected: -1, start: time.Now(), ready: make(chan struct{})}
		if testGate.enter(ctx, w) != nil {
			t.Fatal("stream stalled")
		}
		time.Sleep(time.Millisecond * 6)
		testGate.leave(w)
		lat = append(lat, time.Since(w.start).Microseconds())
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	out.p95 = float64(lat[47]) / 1000
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.wait) != 0 || g.in != [3]int{} {
		t.Fatal("leaked jobs")
	}
	t.Logf("fair=%t synthetic short=%d/%d poll_again=%d returned_busy=%d short_p95_ms=%.3f background=%d bg_overflow=%d duration_s=%.3f throughput=%.2f deferred=%d simulated_stream_p95_ms=%.3f", fair, out.success, out.n, out.retries, out.denied, out.shortP95, out.tt, limited.Load(), duration.Seconds(), float64(out.tt)/duration.Seconds(), g.delayed, out.p95)
	return out
}
func TestMixedComparison(t *testing.T) {
	a := experiment(t, false)
	b := experiment(t, true)
	if b.success <= a.success || b.tt < 1200 {
		t.Fatal(fmt.Sprint(a, b))
	}
}
