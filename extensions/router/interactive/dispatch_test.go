package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWake(t *testing.T) {
	g := newGate("", nil)
	occ := load{Lanes: [3]int{1, 3, 3}, Qbusy: true}
	a, _ := classify([]byte(reqBase + "}"))
	if g.choose(a, occ, -1) != deep {
		t.Fatal()
	}
	b, _ := classify([]byte(reqBase + "}"))
	if g.choose(b, occ, -1) != -1 {
		t.Fatal("should wait for capacity")
	}
	occ.Lanes[1] = 0
	if g.choose(b, occ, -1) != glm {
		t.Fatal("newly available GLM")
	}
	g.finish(a, 200, false, false, false)
	g.finish(b, 200, false, false, false)
}
func TestSafeBoundary(t *testing.T) {
	alone := strings.Replace(part, "OK", "。", 1)
	for _, v := range []struct {
		in    string
		retry bool
	}{
		{sse(role, alone, stop, "[DONE]"), true},
		{sse(role, alone, part, stop, "[DONE]"), false},
		{sse(role, alone, stop), false},
		{sse(role, alone, `{"choices":[{"delta":{"tool_calls":[{}]}}]}`, stop, "[DONE]"), false},
		{sse(role, strings.Replace(part, "OK", "?", 1), stop, "[DONE]"), false},
		{sse(role, part, stop, "[DONE]"), false},
	} {
		r, empty, _, single := examine(strings.NewReader(v.in), true, true)
		if empty != v.retry || single != v.retry {
			t.Fatal(v)
		}
		if !empty {
			out, _ := io.ReadAll(r)
			if string(out) != v.in {
				t.Fatal("changed bytes")
			}
		}
	}
	w := &streamWriter{ResponseWriter: httptest.NewRecorder()}
	for _, b := range []byte(sse(role, part, stop)) {
		w.Write([]byte{b})
	}
	if !w.stop {
		t.Fatal("missed split stop")
	}
	if !mentionsPunctuation("请只返回一个句号") {
		t.Fatal()
	}
}
func TestExpiredAndCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"version":2,"lanes":[1,3,4],"qbusy":true}`)
	}))
	defer srv.Close()
	g := newGate(srv.URL, srv.Client())
	job, _ := classify([]byte(reqBase + "}"))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if g.pick(ctx, job, -1) != -1 || g.canceled != 1 || g.active != [3]int{} {
		t.Fatal(g.snapshot())
	}
	job.expired = true
	if g.choose(job, load{Qbusy: true, Lanes: [3]int{0, 3, 4}}, deep) != glm {
		t.Fatal("retry blocked by OCR")
	}
}
func TestGuide(t *testing.T) {
	f := map[string]json.RawMessage{}
	for _, role := range []string{"user", "system"} {
		msgs := []map[string]string{{"role": role, "content": "You are a wiki editor tasked with updating an existing wiki page."}, {"role": "user", "content": strings.Repeat("归纳数据", 1500)}}
		f["messages"], _ = json.Marshal(msgs)
		if guidePage(f) != (role == "system") || guidePage(f) {
			t.Fatal("prompt scope")
		}
		var after []map[string]string
		if json.Unmarshal(f["messages"], &after) != nil || msgs[1]["content"] != after[1]["content"] {
			t.Fatal()
		}
	}
}

func TestDocumentSaturation(t *testing.T) {
	g := newGate("", nil)
	v := load{Lanes: [3]int{0, 0, 5}, Qbusy: true}
	for i := 0; i < 8; i++ {
		job, _ := classify([]byte(reqBase + "}"))
		job.expired = true
		if g.choose(job, v, -1) != glm {
			t.Fatal("queued behind a long document")
		}
	}
	if g.active[deep] != 0 || g.active[qwen] != 0 {
		t.Fatal(g.snapshot())
	}
}
