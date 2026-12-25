package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type mock func(*http.Request) (*http.Response, error)

func (m mock) RoundTrip(q *http.Request) (*http.Response, error) { return m(q) }

const id = "job_111111111111111111111111"
const file = "file-222222222222222222222222"
const job = "/v1/tasks/" + id
const upload = job + "/uploads/" + file
const resultURL = "/v1/files/" + file + "/content"

func response(code int, raw string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(raw)), Header: http.Header{"X-Secret": []string{"local-secret"}}, ContentLength: int64(len(raw))}
}
func fixture(t *testing.T, m mock) *relay {
	r := &relay{client: &http.Client{Transport: m, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}, gateway: func() string { return "local-secret" }, peer: func(context.Context, string) bool { return true }, authorize: func(context.Context, string) (bool, error) { return true, nil }, busy: make(chan struct{}, 24)}
	r.start(t.TempDir(), time.Millisecond, time.Millisecond)
	return r
}
func testCall(t *testing.T, r *relay, method, p, tok, data string, want int) string {
	t.Helper()
	q := httptest.NewRequest(method, p, strings.NewReader(data))
	q.Host = host
	q.Header.Set("X-User", "bad")
	q.Header.Set("Authorization", "Bearer wkm_"+strings.Repeat(tok, 64))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, q)
	if w.Code != want || strings.Contains(w.Body.String(), "local-secret") || w.Header().Get("X-Secret") != "" || w.Header().Get("Location") != "" {
		t.Fatalf("%s %s got %d want %d", method, p, w.Code, want)
	}
	return w.Body.String()
}
func body(n int) string {
	return fmt.Sprintf(`{"files":[{"file_name":"user-private.pdf","bytes":%d,"sha256sum":"%x"}],"tier":"standard","output_formats":["default"]}`, n, sha256.Sum256([]byte("pdf")))
}
func create(t *testing.T, r *relay) (string, string, string) {
	t.Helper()
	var data result
	b := testCall(t, r, "POST", "/v1/tasks", "a", body(3), 202)
	if json.Unmarshal([]byte(b), &data) != nil || len(data.Files) != 1 {
		t.Fatal(b)
	}
	return "/v1/tasks/" + data.Task, data.Files[0].Upload.URL, "/v1/files/" + data.Files[0].File + "/content"
}
func TestBoundaryAndIsolation(t *testing.T) {
	var calls atomic.Int32
	r := fixture(t, func(q *http.Request) (*http.Response, error) {
		calls.Add(1)
		if q.URL.Scheme != "https" || q.Host != "gateway.invalid" || q.Header.Get("Authorization") != "Bearer local-secret" || q.Header.Get("X-User") != "" {
			t.Error("boundary")
		}
		switch q.URL.Path {
		case "/v1/health":
			return response(200, `{"status":"ok","features":{"task_output_formats":["default"]}}`), nil
		case "/v1/usage":
			return response(200, "local-secret"), nil
		}
		t.Error("unexpected upstream")
		return response(403, ""), nil
	})
	testCall(t, r, "GET", "/v1/health", "z", "", 403)
	testCall(t, r, "GET", "/v1/models", "a", "", 404)
	testCall(t, r, "GET", "/v1/health?q=1", "a", "", 400)
	testCall(t, r, "POST", "/v1/tasks", "a", body(int(maxDoc)), 202)
	testCall(t, r, "POST", "/v1/tasks", "a", body(int(maxDoc)+1), 413)
	testCall(t, r, "POST", "/v1/tasks", "a", strings.Replace(body(3), "{", `{"model":"paddleocr-vl",`, 1), 400)
	j, u, f := create(t, r)
	testCall(t, r, "GET", j, "b", "", 404)
	testCall(t, r, "GET", f, "b", "", 404)
	testCall(t, r, "PUT", u, "b", "pdf", 404)
	testCall(t, r, "POST", j+"/cancel", "b", "", 404)
	testCall(t, r, "PUT", u, "a", "bad", 422)
	testCall(t, r, "PUT", u, "a", "pdf", 204)
	testCall(t, r, "PUT", u, "a", "pdf", 409)
	testCall(t, r, "POST", j+"/cancel", "a", "", 200)
	if calls.Load() != 0 {
		t.Fatal("unexpected call")
	}
	testCall(t, r, "GET", "/v1/health", "a", "", 200)
	testCall(t, r, "GET", "/v1/usage", "a", "", 200)
	if calls.Load() != 2 {
		t.Fatal("missing auth")
	}
	if l, e := os.ReadDir(r.s.dir); e != nil || len(l) != 0 {
		t.Fatal("retained temporary file")
	}
}
func TestQueueAndRetry(t *testing.T) {
	var creates, uploads, gets, cur, high atomic.Int32
	done := make(chan struct{})
	r := fixture(t, func(q *http.Request) (*http.Response, error) {
		if q.Header.Get("Authorization") != "Bearer local-secret" {
			t.Error("auth")
		}
		switch q.URL.Path {
		case "/v1/tasks":
			b, _ := io.ReadAll(q.Body)
			if strings.Contains(string(b), "private") || !strings.Contains(string(b), `"model":"mineru"`) {
				t.Error("manifest")
			}
			if creates.Add(1) == 1 {
				return response(429, ""), nil
			}
			return response(202, fmt.Sprintf(`{"task_id":%q,"status":"waiting-file","files":[{"status":"waiting-file","file_id":%q,"upload":{"url":%q}}]}`, id, file, upload)), nil
		case upload:
			b, _ := io.ReadAll(q.Body)
			if string(b) != "pdf" || q.ContentLength != 3 {
				t.Error("upload mismatch")
			}
			if uploads.Add(1) <= 2 {
				return response(429, ""), nil
			}
			c := cur.Add(1)
			for h := high.Load(); c > h && !high.CompareAndSwap(h, c); h = high.Load() {
			}
			return response(204, ""), nil
		case job:
			<-done
			cur.Add(-1)
			return response(200, fmt.Sprintf(`{"task_id":%q,"status":"completed","files":[{"status":"completed","file_id":%q,"result_url":%q}]}`, id, file, resultURL)), nil
		case resultURL:
			if gets.Add(1) == 1 {
				return response(429, ""), nil
			}
			return response(200, "zip"), nil
		}
		return response(400, ""), nil
	})
	r.workers(t.Context())
	var js, fs []string
	for range 7 {
		j, u, f := create(t, r)
		testCall(t, r, "PUT", u, "a", "pdf", 204)
		js = append(js, j)
		fs = append(fs, f)
	}
	for n := 0; n < 200 && cur.Load() != 2; n++ {
		time.Sleep(time.Millisecond)
	}
	if cur.Load() != 2 || len(r.s.ready) != 5 {
		t.Error("wrong parallelism")
	}
	close(done)
	for i, j := range js {
		for n := 0; n < 200; n++ {
			b := testCall(t, r, "GET", j, "a", "", 200)
			if strings.Contains(b, "completed") {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if testCall(t, r, "GET", fs[i], "a", "", 200) != "zip" {
			t.Fatal("zip")
		}
	}
	if creates.Load() != 8 || uploads.Load() != 9 || high.Load() != 2 || gets.Load() != 8 {
		t.Fatal("wrong retries or peak")
	}
	t.Log("7 complete, 2 parallel, 5 waiting, create/PUT/download 429 recovered")
}
func TestNoReplay(t *testing.T) {
	var calls atomic.Int32
	r := fixture(t, func(q *http.Request) (*http.Response, error) { calls.Add(1); return response(413, ""), nil })
	r.workers(t.Context())
	j, u, _ := create(t, r)
	testCall(t, r, "PUT", u, "a", "pdf", 204)
	for range 200 {
		if strings.Contains(testCall(t, r, "GET", j, "a", "", 200), "413") {
			if calls.Load() != 1 {
				t.Fatal("413 retried")
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("missing 413")
}
