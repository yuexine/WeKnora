package main

import (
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

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }
func TestStreamLarge(t *testing.T) {
	if os.Getenv("RELAY_TEST_LARGE") != "yes" {
		t.Skip("opt-in 600 MiB staging test")
	}
	var puts atomic.Int32
	h := sha256.New()
	io.CopyN(h, zeros{}, maxDoc)
	sum := fmt.Sprintf("%x", h.Sum(nil))
	r := fixture(t, func(q *http.Request) (*http.Response, error) {
		switch q.URL.Path {
		case "/v1/tasks":
			return response(202, fmt.Sprintf(`{"task_id":%q,"status":"waiting-file","files":[{"status":"waiting-file","file_id":%q,"upload":{"url":%q}}]}`, id, file, upload)), nil
		case upload:
			v := sha256.New()
			if n, e := io.Copy(v, q.Body); e != nil || n != maxDoc || fmt.Sprintf("%x", v.Sum(nil)) != sum {
				t.Error("corrupt upload")
			}
			if puts.Add(1) == 1 {
				return response(429, ""), nil
			}
			return response(204, ""), nil
		case job:
			return response(200, fmt.Sprintf(`{"task_id":%q,"status":"completed","files":[{"status":"completed","file_id":%q,"result_url":%q}]}`, id, file, resultURL)), nil
		}
		return response(400, ""), nil
	})
	r.workers(t.Context())
	var j result
	m := strings.Replace(body(int(maxDoc)), fmt.Sprintf("%x", sha256.Sum256([]byte("pdf"))), sum, 1)
	if json.Unmarshal([]byte(testCall(t, r, "POST", "/v1/tasks", "a", m, 202)), &j) != nil {
		t.Fatal("manifest")
	}
	req := httptest.NewRequest("PUT", j.Files[0].Upload.URL, io.LimitReader(zeros{}, maxDoc))
	req.Host = host
	req.ContentLength = maxDoc
	req.Header.Set("Authorization", "Bearer wkm_"+strings.Repeat("a", 64))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
	for range 600 {
		if strings.Contains(testCall(t, r, "GET", "/v1/tasks/"+j.Task, "a", "", 200), "completed") {
			if puts.Load() != 2 {
				t.Fatal("replay count")
			}
			t.Logf("%d staged, retry after 429, identical SHA-256 both PUT streams", maxDoc)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("not ready")
}
