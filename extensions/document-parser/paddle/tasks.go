package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Tencent/WeKnora/extensions/document-parser/internal/config"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var docMax = config.MB("MAX_FILE_SIZE_MB", 50)
var outputMax = config.MB("WK_RESULT_MB", 128)

const taskRoute = "/internal/async-document"

var taskBudget = config.Budget("WEKNORA_PADDLEOCR_VL_TIMEOUT")
var oneDocument = make(chan struct{}, config.Int("WK_OCR_LARGE_SLOTS", 1, 16))
var tidOK = regexp.MustCompile("^job_[a-f0-9]{24}$")
var fidOK = regexp.MustCompile("^file-[a-f0-9]{24}$")

type event struct {
	ID     string `json:"task_id"`
	Status string
	Files  []struct {
		ID     string `json:"file_id"`
		Status string
		URL    string `json:"result_url"`
		Upload struct{ URL string }
		Pages  int `json:"completed_pages"`
		Total  int `json:"total_pages"`
	}
}
type asyncClient struct {
	g    gateway
	auth string
	poll time.Duration
}

func sleepFor(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// Only explicit backpressure is replayed. A broken connection after POST or PUT is ambiguous.
func (a asyncClient) call(ctx context.Context, method, path string, data []byte, f *os.File, n int64) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		var b io.Reader
		if f != nil {
			b = io.NewSectionReader(f, 0, n)
		} else if len(data) > 0 {
			b = bytes.NewReader(data)
		}
		r, err := http.NewRequestWithContext(ctx, method, a.g.base+path, b)
		if err != nil {
			return nil, err
		}
		r.Header.Set("Authorization", a.auth)
		if f != nil {
			r.ContentLength = n
			r.Header.Set("Content-Type", "application/octet-stream")
		} else if len(data) > 0 {
			r.Header.Set("Content-Type", "application/json")
		}
		v, e := a.g.client.Do(r)
		if e != nil {
			return nil, e
		}
		if v.StatusCode != 429 || attempt >= 12 || strings.HasSuffix(path, "/cancel") {
			return v, nil
		}
		v.Body.Close()
		d := 2 << min(attempt, 4)
		if h := v.Header.Get("Retry-After"); h != "" {
			t, e := strconv.Atoi(h)
			if e != nil || t > 120 || t < 0 {
				return nil, errors.New("retry interval")
			}
			d = max(d, t)
		}
		if !sleepFor(ctx, time.Duration(d)*time.Second) {
			return nil, ctx.Err()
		}
	}
}
func (a asyncClient) info(ctx context.Context, path string, data []byte) (event, error) {
	var ev event
	c, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	method := "GET"
	want := 200
	if len(data) != 0 {
		method = "POST"
		want = 202
	}
	r, e := a.call(c, method, path, data, nil, 0)
	if e != nil {
		return ev, e
	}
	defer r.Body.Close()
	if r.StatusCode != want {
		return ev, errors.New("task status")
	}
	b, e := io.ReadAll(io.LimitReader(r.Body, 65537))
	if e != nil || len(b) > 65536 || json.Unmarshal(b, &ev) != nil || !tidOK.MatchString(ev.ID) || len(ev.Files) != 1 || !fidOK.MatchString(ev.Files[0].ID) || ev.Status != ev.Files[0].Status {
		return ev, errors.New("invalid receipt")
	}
	return ev, nil
}
func (a asyncClient) submit(ctx context.Context, f *os.File, n int64, name, digest string) (*http.Response, error) {
	manifest, _ := json.Marshal(map[string]any{"model": modelID, "files": []any{map[string]any{"bytes": n, "file_name": name, "sha256sum": digest}}})
	ev, e := a.info(ctx, "/v1/tasks", manifest)
	if e != nil {
		return nil, e
	}
	job, id := "/v1/tasks/"+ev.ID, ev.Files[0].ID
	finished := false
	defer func() {
		if !finished {
			c, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			if v, err := a.call(c, "POST", job+"/cancel", nil, nil, 0); err == nil {
				v.Body.Close()
			}
		}
	}()
	put := job + "/uploads/" + id
	if ev.Status != "waiting-file" || ev.Files[0].Upload.URL != put {
		return nil, errors.New("unexpected upload")
	}
	c, stop := context.WithTimeout(ctx, 9*time.Minute)
	v, e := a.call(c, "PUT", put, nil, f, n)
	if e == nil {
		v.Body.Close()
	}
	stop()
	if e != nil || v.StatusCode != 204 {
		return nil, errors.New("upload")
	}
	f.Close()
	log.Printf("ASYNC_ACCEPTED model=%s bytes=%d", modelID, n)
	retries := 0
	for sleepFor(ctx, a.poll) {
		state, err := a.info(ctx, job, nil)
		if err != nil {
			retries++
			if retries > 4 {
				return nil, err
			}
			continue
		}
		retries = 0
		entry := state.Files[0]
		if state.ID != ev.ID || entry.ID != id {
			return nil, errors.New("identity mismatch")
		}
		switch state.Status {
		case "running":
			continue
		case "failed", "canceled":
			finished = true
			return nil, errors.New("parse")
		case "completed":
			finished = true
			path := "/v1/files/" + id + "/content"
			if entry.URL != path || entry.Total < 1 || entry.Pages != entry.Total {
				return nil, errors.New("partial result")
			}
			result, err := a.call(ctx, "GET", path, nil, nil, 0)
			if err != nil {
				return nil, err
			}
			if result.StatusCode != 200 || result.ContentLength <= 0 || result.ContentLength > outputMax || !strings.HasPrefix(result.Header.Get("Content-Type"), "application/json") {
				result.Body.Close()
				return nil, errors.New("invalid result")
			}
			log.Printf("ASYNC_COMPLETE model=%s bytes=%d pages=%d", modelID, n, entry.Total)
			return result, nil
		default:
			return nil, errors.New("unexpected state")
		}
	}
	return nil, ctx.Err()
}
func (g gateway) document(w http.ResponseWriter, r *http.Request, dir string) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "POST" || r.RequestURI != taskRoute || r.Header.Get("Content-Encoding") != "" || r.Header.Get("Content-Type") != "application/octet-stream" {
		http.Error(w, "invalid document", 400)
		return
	}
	if r.ContentLength <= 0 || r.ContentLength > docMax {
		http.Error(w, "size", 413)
		return
	}
	select {
	case oneDocument <- struct{}{}:
		defer func() { <-oneDocument }()
	default:
		w.Header().Set("Retry-After", "3")
		http.Error(w, "busy", 429)
		return
	}
	var stat syscall.Statfs_t
	if syscall.Statfs(dir, &stat) != nil || uint64(stat.Bavail)*uint64(stat.Bsize) < uint64(r.ContentLength)+(8<<30) {
		http.Error(w, "storage", 503)
		return
	}
	ctx, stop := context.WithTimeout(r.Context(), taskBudget)
	defer stop()
	f, err := os.CreateTemp(dir, "parse-")
	if err != nil {
		http.Error(w, "spool", 503)
		return
	}
	defer f.Close()
	if os.Remove(f.Name()) != nil {
		http.Error(w, "spool unlink", 503)
		return
	}
	sum := sha256.New()
	n, e := io.Copy(io.MultiWriter(f, sum), http.MaxBytesReader(w, r.Body, docMax))
	if e != nil || n != r.ContentLength {
		http.Error(w, "body", 400)
		return
	}
	var h [8]byte
	if _, e = f.ReadAt(h[:], 0); e != nil {
		http.Error(w, "header", 400)
		return
	}
	name := ""
	switch {
	case bytes.HasPrefix(h[:], []byte("%PDF-")):
		name = "document.pdf"
	case bytes.HasPrefix(h[:], []byte{255, 216, 255}):
		name = "document.jpg"
	case string(h[:]) == "\x89PNG\r\n\x1a\n":
		name = "document.png"
	default:
		http.Error(w, "format", 415)
		return
	}
	key, err := os.ReadFile(g.dir + "/key")
	if err != nil || len(key) < 16 {
		http.Error(w, "authorization", 503)
		return
	}
	wait, cancel := context.WithTimeout(ctx, 7*time.Minute)
	release, ok := g.policy.enter(wait)
	cancel()
	if !ok {
		http.Error(w, "admission timeout", 503)
		return
	}
	defer release()
	a := asyncClient{g, "Bearer " + strings.TrimSpace(string(key)), 3 * time.Second}
	result, e := a.submit(ctx, f, n, name, hex.EncodeToString(sum.Sum(nil)))
	if e != nil {
		log.Printf("ASYNC_STOP bytes=%d timeout=%t", n, ctx.Err() != nil)
		http.Error(w, "async parsing failed", 502)
		return
	}
	defer result.Body.Close()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.FormatInt(result.ContentLength, 10))
	if _, e = io.CopyN(w, result.Body, result.ContentLength); e != nil {
		log.Print("incomplete result transfer")
	}
}
