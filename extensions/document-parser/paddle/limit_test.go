package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDynamic(t *testing.T) {
	var n atomic.Int32
	g := newGate(func(context.Context) int { return int(n.Load()) }, time.Millisecond)
	try := func(want bool) func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
		defer cancel()
		release, ok := g.enter(ctx)
		if ok != want {
			t.Fatalf("limit=%d active=%d got:%t", n.Load(), len(g.busy), ok)
		}
		return release
	}
	try(false)
	n.Store(2)
	a := try(true)
	b := try(true)
	try(false)
	n.Store(1)
	a()
	try(false)
	b()
	c := try(true)
	n.Store(0)
	c()
	try(false)
	n.Store(2)
	try(true)()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := g.enter(ctx); ok || len(g.busy) != 0 {
		t.Fatal("leak")
	}
}
func TestSignal(t *testing.T) {
	now := time.Now()
	p := filepath.Join(t.TempDir(), "state")
	if readLimit(p, now) != 0 {
		t.Fatal("missing")
	}
	for _, x := range []struct{ stamp, n, want int }{{0, 2, 2}, {-100, 1, 1}, {0, 0, 0}, {-1501, 2, 0}, {50, 1, 0}, {0, 3, 0}} {
		if err := os.WriteFile(p, []byte(fmt.Sprintf("%d %d\n", now.UnixMilli()+int64(x.stamp), x.n)), 0600); err != nil {
			t.Fatal(err)
		}
		if got := readLimit(p, now); got != x.want {
			t.Fatal(x, got)
		}
	}
}
func TestRemoteLimit(t *testing.T) {
	dir := t.TempDir()
	if os.WriteFile(dir+"/key", []byte("testcredentialonly"), 0600) != nil {
		t.Fatal()
	}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/v1/gateway/quota" && r.Header.Get("Authorization") == "Bearer testcredentialonly" {
			fmt.Fprint(w, quotaFixture(5, 0, 0))
			return
		}
		if r.Method != "HEAD" || r.URL.Path != ocrAPI || r.Header.Get("Authorization") != "Bearer testcredentialonly" {
			t.Error("poll")
		}
		w.Header().Set("X-OCR-Limit", "2")
		w.WriteHeader(204)
	}))
	f := remoteLimit(h.URL, dir, h.Client())
	if f(context.Background()) != 2 {
		t.Fatal()
	}
	h.Close()
	if f(context.Background()) != 0 {
		t.Fatal("must fail closed")
	}
}

func quotaFixture(total, q, o int) string {
	return fmt.Sprintf(`{"total":{"concurrent":{"limit":8,"running":%d}},"models":{"qwen":{"concurrent":{"running":%d}},"paddleocr-vl":{"concurrent":{"running":%d}}}}`, total, q, o)
}
func TestProtectedLane(t *testing.T) {
	for _, x := range [][4]int{{7, 0, 0, 0}, {7, 1, 0, 1}, {8, 1, 1, 1}, {7, 0, 1, 1}, {6, 0, 1, 2}, {3, 0, 0, 2}, {8, 1, 0, 0}} {
		if got := quotaLimit(strings.NewReader(quotaFixture(x[0], x[1], x[2])), 2); got != x[3] {
			t.Fatal(x, got)
		}
	}
	if quotaLimit(strings.NewReader("{}"), 2) != 0 {
		t.Fatal("missing quota")
	}
}

func TestLegacyOnlyOnPostOnly(t *testing.T) {
	d := t.TempDir()
	if os.WriteFile(d+"/key", []byte("dummy-opaque-test-token"), 0600) != nil {
		t.Fatal()
	}
	for _, tc := range []struct {
		code  int
		allow string
		want  int
	}{{405, "POST", 1}, {405, "", 0}, {503, "POST", 0}, {204, "", 0}, {403, "POST", 0}} {
		c := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/gateway/quota" {
				fmt.Fprint(w, quotaFixture(1, 0, 0))
				return
			}
			w.Header().Set("Allow", tc.allow)
			w.WriteHeader(tc.code)
		}))
		got := remoteLimit(c.URL, d, c.Client())(context.Background())
		c.Close()
		if got != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestReleaseWakesWaiter(t *testing.T) {
	checked := make(chan struct{}, 4)
	g := newGate(func(context.Context) int {
		select {
		case checked <- struct{}{}:
		default:
		}
		return 1
	}, 5*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done, ok := g.enter(ctx)
	if !ok {
		t.Fatal()
	}
	<-checked
	next := make(chan bool, 1)
	go func() {
		release, ok := g.enter(ctx)
		if ok {
			release()
		}
		next <- ok
	}()
	select {
	case <-checked:
	case <-ctx.Done():
		t.Fatal("not waiting")
	}
	done()
	select {
	case success := <-next:
		if !success {
			t.Fatal("not woken")
		}
	case <-ctx.Done():
		t.Fatal("tick was used despite release")
	}
}

func TestRaisedKeyLimit(t *testing.T) {
	for _, x := range [][5]int{{16, 9, 0, 0, 2}, {16, 15, 0, 0, 0}, {16, 15, 1, 0, 1}, {16, 16, 1, 1, 1}, {16, 17, 1, 0, 0}, {64, 8, 0, 0, 2}, {65, 8, 0, 0, 0}} {
		payload := strings.Replace(quotaFixture(x[1], x[2], x[3]), `"limit":8`, fmt.Sprintf(`"limit":%d`, x[0]), 1)
		if got := quotaLimit(strings.NewReader(payload), 2); got != x[4] {
			t.Fatal(x, got)
		}
	}
}
