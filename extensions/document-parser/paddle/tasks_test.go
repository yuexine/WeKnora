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

func TestAsyncDocument(t *testing.T) {
	for _, mode := range []string{"ok", "redirect", "partial", "retry"} {
		t.Run(mode, func(t *testing.T) {
			const job = "job_00112233445566778899aabb"
			const file = "file-ffee2233445566778899ccdd"
			path := "/v1/tasks/" + job
			put := path + "/uploads/" + file
			get := "/v1/files/" + file + "/content"
			raw := "%PDF-1.6 This is only a test."
			var uploads, aborted atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer local-test-credential" {
					t.Error("credential")
				}
				switch r.URL.Path {
				case "/v1/tasks":
					var b struct {
						Model string
						Files []struct {
							Bytes     int
							Sha256sum string
						}
					}
					if json.NewDecoder(r.Body).Decode(&b) != nil || b.Model != modelID || len(b.Files) != 1 || b.Files[0].Bytes != len(raw) || b.Files[0].Sha256sum != fmt.Sprintf("%x", sha256.Sum256([]byte(raw))) {
						t.Error("manifest")
					}
					u := put
					if mode == "redirect" {
						u = "https://invalid.test"
					}
					w.WriteHeader(202)
					fmt.Fprintf(w, `{"task_id":%q,"status":"waiting-file","files":[{"status":"waiting-file","file_id":%q,"upload":{"url":%q}}]}`, job, file, u)
				case put:
					b, _ := io.ReadAll(r.Body)
					if string(b) != raw || r.Method != "PUT" {
						t.Error("upload")
					}
					if uploads.Add(1) == 1 && mode == "retry" {
						w.WriteHeader(429)
						return
					}
					w.WriteHeader(204)
				case path:
					pages := 2
					if mode == "partial" {
						pages = 1
					}
					fmt.Fprintf(w, `{"task_id":%q,"status":"completed","files":[{"status":"completed","file_id":%q,"result_url":%q,"completed_pages":%d,"total_pages":2}]}`, job, file, get, pages)
				case get:
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, `{"ok":true}`)
				case path + "/cancel":
					aborted.Add(1)
				default:
					t.Error("unknown route")
				}
			}))
			defer up.Close()
			d := t.TempDir()
			os.WriteFile(d+"/key", []byte("local-test-credential"), 0600)
			g := gateway{up.URL, d, up.Client(), make(chan struct{}, 2), newGate(func(context.Context) int { return 1 }, time.Millisecond)}
			r := httptest.NewRequest("POST", taskRoute, strings.NewReader(raw))
			r.Header.Set("Content-Type", "application/octet-stream")
			w := httptest.NewRecorder()
			g.document(w, r, d)
			switch mode {
			case "redirect":
				if w.Code != 502 || aborted.Load() != 1 || uploads.Load() != 0 {
					t.Fatal(w.Code)
				}
			case "partial":
				if w.Code != 502 {
					t.Fatal(w.Code)
				}
			default:
				if w.Code != 200 || w.Body.String() != `{"ok":true}` || aborted.Load() != 0 || (mode == "retry" && uploads.Load() != 2) {
					t.Fatal(w.Code)
				}
			}
			if entries, _ := os.ReadDir(d); len(entries) != 1 {
				t.Fatal("orphan files")
			}
			r.ContentLength = docMax + 1
			w = httptest.NewRecorder()
			g.document(w, r, d)
			if w.Code != 413 {
				t.Fatal(w.Code)
			}
		})
	}
}
