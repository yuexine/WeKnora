// Single-process asynchronous Tasks adapter. All user-visible IDs are local.
// The queue contains only descriptors of anonymous files, never the document bytes.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Tencent/WeKnora/extensions/document-parser/internal/config"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var maxDoc = config.MB("MAX_FILE_SIZE_MB", 50)
var maxResult = config.MB("WK_RESULT_MB", 128)
var maxOutstanding = config.Int("WK_MINERU_QUEUE", 18, 1024)
var workerCount = config.Int("WK_MINERU_WORKERS", 2, 64)
var lifetime = config.Budget("WEKNORA_MINERU_TIMEOUT")

type item struct {
	Name string `json:"file_name"`
	Size int64  `json:"bytes"`
	SHA  string `json:"sha256sum"`
}
type manifest struct {
	Model   string   `json:"model,omitempty"`
	Files   []item   `json:"files"`
	Tier    string   `json:"tier,omitempty"`
	OCR     string   `json:"ocr_mode,omitempty"`
	Outputs []string `json:"output_formats,omitempty"`
}
type work struct {
	owner, job, file         string
	m                        manifest
	ctx                      context.Context
	cancel                   context.CancelFunc
	status, reason, download string
	expires, last            time.Time
	fd                       *os.File
	receiving                bool
	pages, total             int
}
type scheduler struct {
	mu            sync.Mutex
	jobs          map[string]*work
	ready         chan *work
	dir           string
	poll, backoff time.Duration
}

func (r *relay) start(dir string, poll, retry time.Duration) {
	r.s = &scheduler{jobs: map[string]*work{}, ready: make(chan *work, maxOutstanding), dir: dir, poll: poll, backoff: retry}
}
func randomID(prefix string) string {
	var b [12]byte
	rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}
func (j *work) terminal() bool {
	return j.status == "failed" || j.status == "completed" || j.status == "canceled"
}
func (j *work) finish(state, reason string) {
	j.status = state
	j.reason = reason
	j.expires = time.Now().Add(15 * time.Minute)
	j.cancel()
	if j.fd != nil {
		j.fd.Close()
		j.fd = nil
	}
}
func (s *scheduler) prune(now time.Time) int {
	n := 0
	for k, j := range s.jobs {
		if k != j.job {
			continue
		}
		if now.After(j.expires) {
			if !j.terminal() {
				j.finish("canceled", "expired")
			}
			delete(s.jobs, j.job)
			delete(s.jobs, j.file)
			continue
		}
		if !j.terminal() && j.status != "waiting-file" && now.Sub(j.last) > 3*time.Minute {
			j.finish("canceled", "inactive")
		}
		if !j.terminal() {
			n++
		}
	}
	return n
}
func (r *relay) workers(ctx context.Context) {
	for range workerCount {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case j := <-r.s.ready:
					r.execute(j)
				}
			}
		}()
	}
	go func() {
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case t := <-tick.C:
				r.s.mu.Lock()
				r.s.prune(t)
				r.s.mu.Unlock()
			}
		}
	}()
}
func (j *work) snapshot() map[string]any {
	f := map[string]any{"file_id": j.file, "status": j.status}
	if j.status == "waiting-file" {
		f["upload"] = map[string]any{"url": "/v1/tasks/" + j.job + "/uploads/" + j.file, "headers": map[string]string{"Content-Type": "application/octet-stream"}}
	}
	if j.status == "completed" {
		f["result_url"] = "/v1/files/" + j.file + "/content"
	}
	if j.status == "failed" {
		f["error"] = map[string]string{"code": "parse_failed", "message": j.reason}
	}
	if j.total > 0 {
		f["completed_pages"] = j.pages
		f["total_pages"] = j.total
	}
	return map[string]any{"task_id": j.job, "status": j.status, "files": []any{f}}
}
func reply(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
func (s *scheduler) create(w http.ResponseWriter, q *http.Request, owner string) {
	var m manifest
	d := json.NewDecoder(http.MaxBytesReader(w, q.Body, 16<<10))
	d.DisallowUnknownFields()
	if d.Decode(&m) != nil || d.Decode(new(any)) != io.EOF || len(m.Files) != 1 || (m.Model != "" && m.Model != "mineru") || len(m.Outputs) > 1 || len(m.Outputs) == 1 && m.Outputs[0] != "default" {
		reject(w, 400)
		return
	}
	if m.Tier != "" && m.Tier != "basic" && m.Tier != "standard" && m.Tier != "flash" || m.OCR != "" && m.OCR != "auto" && m.OCR != "ocr" && m.OCR != "txt" {
		reject(w, 422)
		return
	}
	a := &m.Files[0]
	if a.Size <= 0 || a.Size > maxDoc {
		reject(w, 413)
		return
	}
	ext := strings.ToLower(path.Ext(a.Name))
	switch ext {
	case ".pdf", ".png", ".jpeg", ".jpg", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx":
	default:
		reject(w, 415)
		return
	}
	a.Name = "document" + ext
	if x, e := hex.DecodeString(a.SHA); e != nil || len(x) != 32 {
		reject(w, 400)
		return
	}
	m.Model = "mineru"
	s.mu.Lock()
	now := time.Now()
	if s.prune(now) >= maxOutstanding || len(s.jobs) >= 8192 {
		s.mu.Unlock()
		w.Header().Set("Retry-After", "30")
		reject(w, 429)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), lifetime)
	j := &work{job: randomID("job_"), file: randomID("file-"), owner: owner, m: m, status: "waiting-file", ctx: ctx, cancel: cancel, last: now, expires: now.Add(10 * time.Minute)}
	s.jobs[j.job] = j
	s.jobs[j.file] = j
	data := j.snapshot()
	s.mu.Unlock()
	reply(w, 202, data)
}
func (r *relay) serveTask(w http.ResponseWriter, q *http.Request, owner string, job, download []string) {
	s := r.s
	if q.URL.Path == "/v1/tasks" {
		s.create(w, q, owner)
		return
	}
	key := ""
	if download != nil {
		key = download[1]
	} else {
		key = job[1]
	}
	s.mu.Lock()
	j := s.jobs[key]
	if j == nil || j.owner != owner || time.Now().After(j.expires) || job != nil && job[3] != "" && job[3] != j.file {
		s.mu.Unlock()
		reject(w, 404)
		return
	}
	j.last = time.Now()
	switch {
	case download != nil:
		url := j.download
		s.mu.Unlock()
		if url == "" {
			reject(w, 409)
			return
		}
		resp, e := r.send(q.Context(), "GET", url, nil, nil, 0, 5)
		if e != nil {
			reject(w, 502)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			reject(w, resp.StatusCode)
			return
		}
		if resp.ContentLength <= 0 || resp.ContentLength > maxResult {
			reject(w, 502)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Length", fmt.Sprint(resp.ContentLength))
		if _, e := io.CopyN(w, resp.Body, resp.ContentLength); e != nil {
			log.Print("result stream incomplete")
		}
		return
	case q.Method == "PUT":
		if j.receiving || j.status != "waiting-file" {
			s.mu.Unlock()
			reject(w, 409)
			return
		}
		j.receiving = true
		s.mu.Unlock()
		s.stage(w, q, j)
		return
	case q.Method == "POST":
		if !j.terminal() {
			j.finish("canceled", "")
		}
	}
	data := j.snapshot()
	s.mu.Unlock()
	reply(w, 200, data)
}
func (s *scheduler) stage(w http.ResponseWriter, q *http.Request, j *work) {
	defer func() { s.mu.Lock(); j.receiving = false; s.mu.Unlock() }()
	a := j.m.Files[0]
	if a.Size != q.ContentLength {
		reject(w, 400)
		return
	}
	var stat syscall.Statfs_t
	if syscall.Statfs(s.dir, &stat) != nil || uint64(stat.Bavail)*uint64(stat.Bsize) < uint64(a.Size)+(2<<30) {
		reject(w, 507)
		return
	}
	f, err := os.CreateTemp(s.dir, "upload-")
	if err != nil {
		reject(w, 507)
		return
	}
	if os.Remove(f.Name()) != nil {
		f.Close()
		reject(w, 507)
		return
	}
	keep := false
	defer func() {
		if !keep {
			f.Close()
		}
	}()
	h := sha256.New()
	n, e := io.Copy(io.MultiWriter(f, h), http.MaxBytesReader(w, q.Body, a.Size))
	if e != nil || n != a.Size {
		reject(w, 400)
		return
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), a.SHA) {
		reject(w, 422)
		return
	}
	s.mu.Lock()
	if j.ctx.Err() != nil || q.Context().Err() != nil {
		s.mu.Unlock()
		reject(w, 409)
		return
	}
	j.last = time.Now()
	j.expires, _ = j.ctx.Deadline()
	j.status = "pending"
	j.fd = f
	select {
	case s.ready <- j:
		keep = true
		depth := len(s.ready)
		s.mu.Unlock()
		log.Printf("queued bytes=%d waiting=%d", n, depth)
		w.WriteHeader(204)
	default:
		j.finish("failed", "Queue full")
		s.mu.Unlock()
		reject(w, 429)
	}
}

func sleep(ctx context.Context, delay time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(delay):
		return true
	}
}

// Replay only on an explicit busy response. In particular, a lost create/PUT
// response is not evidence of rejection. Use an independent reader per try.
func (r *relay) send(ctx context.Context, method, p string, body []byte, f *os.File, n int64, tries int) (*http.Response, error) {
	for k := 0; ; k++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		if f != nil {
			reader = io.NewSectionReader(f, 0, n)
		}
		req, e := http.NewRequestWithContext(ctx, method, upstream+p, reader)
		if e != nil {
			return nil, e
		}
		key := r.gateway()
		if key == "" {
			return nil, errors.New("unavailable")
		}
		req.Header.Set("Authorization", "Bearer "+key)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if f != nil {
			req.ContentLength = n
			req.Header.Set("Content-Type", "application/octet-stream")
		}
		resp, e := r.client.Do(req)
		if e != nil {
			return nil, e
		}
		if resp.StatusCode != 429 || k >= tries {
			return resp, nil
		}
		after, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		if after > 120 {
			return resp, nil
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		delay := max(r.s.backoff<<min(k, 4), time.Duration(max(after, 0))*time.Second)
		log.Printf("gateway busy operation=%s retry=%d delay=%v", method, k+1, delay)
		if !sleep(ctx, delay) {
			return nil, ctx.Err()
		}
	}
}

func (r *relay) execute(j *work) {
	s := r.s
	s.mu.Lock()
	if j.terminal() {
		s.mu.Unlock()
		return
	}
	fd := j.fd
	j.fd = nil
	j.status = "running"
	s.mu.Unlock()
	defer fd.Close()
	start := time.Now()
	url, reason := r.run(j, fd)
	s.mu.Lock()
	if !j.terminal() {
		if reason != "" {
			j.finish("failed", reason)
		} else {
			j.download = url
			j.finish("completed", "")
		}
	}
	log.Printf("status=%s bytes=%d pages=%d/%d elapsed=%s cause=%s", j.status, j.m.Files[0].Size, j.pages, j.total, time.Since(start).Round(time.Second), j.reason)
	s.mu.Unlock()
}

type result struct {
	Task  string `json:"task_id"`
	State string `json:"status"`
	Files []struct {
		File   string `json:"file_id"`
		State  string `json:"status"`
		Result string `json:"result_url"`
		Pages  int    `json:"completed_pages"`
		Total  int    `json:"total_pages"`
		Upload struct {
			URL string `json:"url"`
		} `json:"upload"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"files"`
}

func decode(resp *http.Response) (v result, ok bool) {
	defer resp.Body.Close()
	b, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if e != nil || len(b) > 65536 || json.Unmarshal(b, &v) != nil || len(v.Files) != 1 {
		return v, false
	}
	f := v.Files[0]
	return v, v.State == f.State && jobRE.MatchString("/v1/tasks/"+v.Task+"/uploads/"+f.File) && resultRE.MatchString("/v1/files/"+f.File+"/content")
}
func (r *relay) run(j *work, fd *os.File) (string, string) {
	ctx := j.ctx
	ok, e := r.authorize(ctx, j.owner)
	if e != nil || !ok {
		return "", "Workspace access unavailable"
	}
	body, _ := json.Marshal(j.m)
	resp, e := r.send(ctx, "POST", "/v1/tasks", body, nil, 0, 16)
	if e != nil {
		return "", "Create request failed"
	}
	if resp.StatusCode != 202 {
		resp.Body.Close()
		return "", fmt.Sprintf("Create HTTP %d", resp.StatusCode)
	}
	v, ok := decode(resp)
	if !ok || v.State != "waiting-file" {
		return "", "Invalid create receipt"
	}
	job := "/v1/tasks/" + v.Task
	file := v.Files[0].File
	upload := job + "/uploads/" + file
	terminal := false
	defer func() {
		if !terminal {
			c, stop := context.WithTimeout(context.Background(), 8*time.Second)
			defer stop()
			if a, e := r.send(c, "POST", job+"/cancel", nil, nil, 0, 0); e == nil {
				a.Body.Close()
			}
		}
	}()
	if v.Files[0].Upload.URL != upload {
		return "", "Invalid upload route"
	}
	// A waiting-file manifest expires on the gateway after ten minutes.
	sendCtx, cancel := context.WithTimeout(ctx, 9*time.Minute)
	resp, e = r.send(sendCtx, "PUT", upload, nil, fd, j.m.Files[0].Size, 22)
	if e != nil {
		cancel()
		return "", "Upload timeout or transport failure"
	}
	resp.Body.Close()
	cancel()
	if resp.StatusCode != 204 {
		return "", fmt.Sprintf("Upload HTTP %d", resp.StatusCode)
	}
	fd.Close()
	errorsInRow := 0
	for sleep(ctx, r.s.poll) {
		pollCtx, stop := context.WithTimeout(ctx, 15*time.Second)
		resp, e = r.send(pollCtx, "GET", job, nil, nil, 0, 1)
		if e != nil || resp.StatusCode != 200 {
			stop()
			if resp != nil {
				resp.Body.Close()
				if resp.StatusCode == 404 {
					return "", "Gateway lost task"
				}
			}
			errorsInRow++
			if errorsInRow > 12 {
				return "", "Polling failed"
			}
			continue
		}
		t, valid := decode(resp)
		stop()
		if !valid || t.Task != v.Task || t.Files[0].File != file {
			return "", "Invalid polling response"
		}
		errorsInRow = 0
		f := t.Files[0]
		r.s.mu.Lock()
		if f.Pages != j.pages || f.Total != j.total {
			j.pages = f.Pages
			j.total = f.Total
			log.Printf("progress bytes=%d pages=%d/%d", j.m.Files[0].Size, j.pages, j.total)
		}
		r.s.mu.Unlock()
		switch t.State {
		case "completed":
			terminal = true
			if f.Result != "/v1/files/"+file+"/content" {
				return "", "Invalid result route"
			}
			return f.Result, ""
		case "running", "pending":
			continue
		case "failed", "canceled":
			terminal = true
			switch f.Error.Message {
			case "Document queue full", "Document timeout", "Document parsing failed", "Document service unavailable":
				return "", f.Error.Message
			}
			return "", "Gateway task " + t.State
		default:
			return "", "Unexpected task state"
		}
	}
	return "", "Queue or parse deadline exceeded"
}
