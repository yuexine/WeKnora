package main

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGuard(t *testing.T) {
	for _, bad := range []string{"", `{}`, `{"file":"https://example.com","fileType":0}`, `{"file":"JVBERi0x","file":"http://test","fileType":0}`, `{"file":"x","fileType":3}`, `{"file":"notb64!!","fileType":1}`, `{"file":"dGVzdA==","fileType":0}`, `{"File":"JVBERi0x","fileType":0}`, `{"file":"http://test","file":"JVBERi0x","fileType":0}`} {
		if validate([]byte(bad)) {
			t.Fatal(bad)
		}
	}
	for _, ok := range []string{`{"file":"JVBERi0x","fileType":0}`, `{"fileType":1,"file":"dGVzdA=="}`} {
		if !validate([]byte(ok)) {
			t.Fatal(ok)
		}
	}
}
func TestProxy(t *testing.T) {
	var count, active atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("credentials forwarded")
		}
		if r.Method == "GET" && r.URL.Path == "/health" {
			w.Write([]byte("healthy"))
			return
		}
		if r.Method != "POST" || r.URL.Path != layout {
			t.Error("unexpected upstream")
		}
		data, _ := io.ReadAll(r.Body)
		if !validate(data) {
			t.Error("unexpected payload")
		}
		if active.Add(1) > 1 {
			t.Error("concurrency")
		}
		count.Add(1)
		time.Sleep(time.Millisecond * 20)
		active.Add(-1)
		w.Write([]byte("done"))
	}))
	defer up.Close()
	native := httptest.NewServer(&bridge{native: true, client: up.Client(), upstream: up.URL, slots: make(chan struct{}, 1)})
	defer native.Close()
	front := httptest.NewServer(&bridge{client: native.Client(), upstream: native.URL, slots: make(chan struct{}, 1)})
	defer front.Close()
	sample := `{"fileType":0,"file":"` + base64.StdEncoding.EncodeToString([]byte("%PDF-1.4")) + `"}`
	test := func(method, path, body string, status int) {
		req, _ := http.NewRequest(method, front.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "dummy")
		req.Header.Set("Content-Type", "application/json")
		res, e := front.Client().Do(req)
		if e != nil {
			t.Error(e)
			return
		}
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Errorf("%s %s expected %d got %d", method, path, status, res.StatusCode)
		}
	}
	test("GET", layout, "", 200)
	test("GET", "/other", "", 404)
	test("POST", "/health", "", 405)
	test("POST", layout+"?target=x", sample, 404)
	test("POST", layout, `{"fileType":0,"file":"http://localhost"}`, 502)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); test("POST", layout, sample, 200) }()
	}
	wg.Wait()
	if count.Load() != 4 {
		t.Fatal(count.Load())
	}
}
