package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the actual WeKnora handler with a slow server and independent
// changes in legacy work and shared quota. No production addresses.
func TestSaturation(t *testing.T) {
	var capNow, other, live, peak, started atomic.Int32
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/key", []byte("only-for-loopback-testing"), 0600); err != nil {
		t.Fatal(err)
	}
	other.Store(7)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "HEAD":
			w.Header().Set("X-OCR-Limit", fmt.Sprint(capNow.Load()))
			w.WriteHeader(204)
		case "GET":
			n := int(live.Load())
			fmt.Fprint(w, quotaFixture(int(other.Load())+n, 0, n))
		case "POST":
			n := live.Add(1)
			defer live.Add(-1)
			started.Add(1)
			for p := peak.Load(); p < n && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			time.Sleep(12 * time.Millisecond)
			io.WriteString(w, `{"errorCode":0}`)
		}
	}))
	defer up.Close()
	g := gateway{up.URL, dir, up.Client(), make(chan struct{}, 2), newGate(remoteLimit(up.URL, dir, up.Client()), time.Millisecond)}
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest("POST", layout, strings.NewReader(`{"file":"JVBERi0x","fileType":0}`))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			g.ServeHTTP(w, r)
			if w.Code != 200 || w.Body.String() != `{"errorCode":0}` {
				t.Error(w.Code)
			}
		}()
	}
	time.Sleep(20 * time.Millisecond)
	capNow.Store(2)
	time.Sleep(20 * time.Millisecond)
	if started.Load() != 0 {
		t.Error("borrowed reserved Qwen slot")
	}
	capNow.Store(1)
	other.Store(3)
	for i := 0; i < 200 && started.Load() < 3; i++ {
		time.Sleep(time.Millisecond)
	}
	if peak.Load() != 1 {
		t.Error("single", peak.Load())
	}
	capNow.Store(0)
	time.Sleep(40 * time.Millisecond)
	frozen := started.Load()
	time.Sleep(25 * time.Millisecond)
	if started.Load() != frozen || live.Load() != 0 {
		t.Error("drain")
	}
	capNow.Store(2)
	wg.Wait()
	if peak.Load() != 2 || live.Load() != 0 || started.Load() != 40 || len(g.policy.busy) != 0 || len(g.slots) != 0 {
		t.Error("double or leak")
	}
}
