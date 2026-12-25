package main

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestElastic(t *testing.T) {
	var busy atomic.Bool
	busy.Store(true)
	g := &gate{in: [3]int{1, 2, 4}, shortDemand: busy.Load}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	long := &job{pin: deep, ready: make(chan struct{}), selected: -1, start: time.Now()}
	done := make(chan error, 1)
	go func() { done <- g.enter(ctx, long) }()
	for g.queued.Load() == 0 && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	if ctx.Err() != nil {
		t.Fatal("admitted background on demand")
	}
	select {
	case <-done:
		t.Fatal("early")
	default:
	}
	chat := &job{pin: deep, stream: true, ready: make(chan struct{}), selected: -1, start: time.Now()}
	if g.enter(ctx, chat) != nil {
		t.Fatal("chat blocked")
	}
	g.leave(chat)
	busy.Store(false)
	if <-done != nil {
		t.Fatal("did not lend capacity back")
	}
	g.leave(long)
	if g.delayed != 1 || g.in != [3]int{1, 2, 4} {
		t.Fatal(g.snapshot())
	}
}
func TestExpiryAndFairness(t *testing.T) {
	now := time.Now()
	p := t.TempDir() + "/signal"
	if demandAt(p, now) {
		t.Fatal()
	}
	if os.WriteFile(p, nil, 0600) != nil || !demandAt(p, time.Now()) || demandAt(p, now.Add(2*time.Second)) {
		t.Fatal("expiry")
	}
	g := &gate{in: [3]int{0, 1, 2}, shortDemand: func() bool { return false }}
	w := &job{}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.yieldToShort(w, now) {
		t.Fatal("lost idle capacity")
	}
	g.shortDemand = func() bool { return true }
	if !g.yieldToShort(w, now) || g.yieldToShort(w, now.Add(3*time.Second)) {
		t.Fatal("starvation or missing direct demand")
	}
	g.wake.Stop()
}
func TestCancelDuringDeferral(t *testing.T) {
	g := &gate{in: [3]int{1, 2, 4}, shortDemand: func() bool { return true }}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	j := &job{pin: deep, ready: make(chan struct{}), selected: -1, start: time.Now()}
	if g.enter(ctx, j) == nil {
		t.Fatal("lost cancel")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.wait) > 0 || g.in != [3]int{1, 2, 4} {
		t.Fatal("leak")
	}
	g.wake.Stop()
}
