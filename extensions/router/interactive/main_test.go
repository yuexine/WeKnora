package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const stop = `{"choices":[{"index":0,"finish_reason":"stop","delta":{}}]}`
const role = `{"choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`
const part = `{"choices":[{"index":0,"delta":{"content":"OK"}}]}`
const blankJSON = `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":""}}]}`
const normal = `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"OK"}}]}`

func sse(parts ...string) string {
	return "data: " + strings.Join(parts, "\r\n\r\ndata: ") + "\r\n\r\n"
}

const reqBase = `{"model":"wk-auto","messages":[{"role":"user","content":"payload"}]`

func do(g *gate, b string) *httptest.ResponseRecorder {
	q := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(b))
	q.Header.Set("Authorization", "Bearer sk-mock")
	q.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	g.ServeHTTP(w, q)
	return w
}
func TestPrefix(t *testing.T) {
	for i, b := range []string{sse(role, part, stop, "[DONE]"), sse(role, stop), sse(role, "[DONE]"), sse(role, `{"error":{"message":"bad"}}`, stop, "[DONE]"), sse(role, strings.Replace(stop, "stop", "length", 1), "[DONE]"), sse(role, `{"choices":[{"delta":{"tool_calls":[{"name":"x"}]}}]}`, stop, "[DONE]"), sse(role, `{"choices":[{"delta":{"reasoning_content":"thinking"}}]}`, stop, "[DONE]"), sse(role, `{"choices":[{"delta":{"refusal":"x"}}]}`, stop, "[DONE]"), sse(role, strings.Repeat("x", 20000)), strings.Repeat(": heartbeat\n", 9000), sse(role, "{broken", "[DONE]")} {
		r, empty, _ := inspect(strings.NewReader(b), true)
		if empty {
			t.Fatal(i)
		}
		data, _ := io.ReadAll(r)
		if !bytes.Equal(data, []byte(b)) {
			t.Fatal(i)
		}
	}
}
func TestRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, first, second, extra string
		stream                     bool
		code, intended             int
	}{
		{"stream", sse(role, stop, "[DONE]"), sse(role, part, stop, "[DONE]"), "", true, 200, 2},
		{"blankJSON", blankJSON, normal, "", false, 200, 2},
		{"normal", normal, "", "", false, 200, 1},
		{"double", sse(role, stop, "[DONE]"), sse(role, stop, "[DONE]"), "", true, 502, 2},
		{"tools", sse(role, stop, "[DONE]"), "", `,"tools":[{"type":"function"}]`, true, 200, 1},
		{"disconnect", sse(role, part), "", "", true, 200, 1},
		{"noStop", sse(role, "[DONE]"), "", "", true, 200, 1},
		{"multiple", blankJSON, "", `,"n":2`, false, 200, 1},
		{"rate", "rate", "", "", false, 429, 1},
		{"error", "error", "", "", false, 503, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var n atomic.Int32
			var selected [2]string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/health" {
					fmt.Fprint(w, `{"version":2}`)
					return
				}
				i := int(n.Add(1)) - 1
				var m meta
				json.NewDecoder(r.Body).Decode(&m)
				selected[i] = m.Model
				if tc.name == "error" || tc.name == "rate" {
					w.WriteHeader(tc.code)
				}
				if i == 0 {
					io.WriteString(w, tc.first)
				} else {
					io.WriteString(w, tc.second)
				}
			}))
			defer srv.Close()
			g := newGate(srv.URL, srv.Client())
			resp := do(g, reqBase+fmt.Sprintf(`,"stream":%v`, tc.stream)+tc.extra+"}")
			if resp.Code != tc.code || int(n.Load()) != tc.intended || g.n != 0 || g.active != [3]int{} {
				t.Fatal(resp.Code, n.Load(), g.snapshot())
			}
			if tc.intended == 2 {
				if selected[0] == selected[1] || g.retry != 1 {
					t.Fatal(selected)
				}
				if tc.code == 200 && (g.recovered != 1 || resp.Body.String() != tc.second) {
					t.Fatal(g.snapshot())
				}
			} else if resp.Body.String() != tc.first {
				t.Fatal("output changed")
			}
		})
	}
}
func TestBalance(t *testing.T) {
	g := newGate("", nil)
	for j := 0; j < 32; j++ {
		a, _ := classify([]byte(reqBase + "}"))
		g.choose(a, load{}, -1)
		g.finish(a, 200, false, false, false)
	}
	if g.autoCount != [3]int{0, 32, 0} {
		t.Fatal(g.autoCount)
	}
	for j := 0; j < 12; j++ {
		a, _ := classify([]byte(reqBase + "}"))
		if g.choose(a, load{Lanes: [3]int{0, 3, 2}, Qbusy: true}, -1) != deep {
			t.Fatal("occupied lane")
		}
		g.finish(a, 200, false, false, false)
	}
}
func TestWikiMedia(t *testing.T) {
	g := newGate("", nil)
	job, _ := classify([]byte(`{"model":"wk-auto","messages":[{"content":[{"type":"image_url"}]}]}`))
	if job.safe || g.choose(job, load{Qbusy: true}, -1) != qwen {
		t.Fatal("vision")
	}
	a := []byte(`{"model":"wk-wiki-ds","messages":[{"role":"user","content":"keep"}],"max_tokens":32768,"chat_template_kwargs":{"enable_thinking":true}}`)
	b, _ := classify(a)
	if g.choose(b, load{}, -1) != deep {
		t.Fatal("wiki")
	}
	data, err := adapt(a, b)
	if err != nil || !strings.Contains(string(data), `"enable_thinking":false`) || !strings.Contains(string(data), `"max_tokens":32768`) || !strings.Contains(string(data), `"content":"keep"`) {
		t.Fatal(string(data))
	}
}
func TestParallel(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			fmt.Fprint(w, `{"version":2}`)
			return
		}
		time.Sleep(45 * time.Millisecond)
		fmt.Fprint(w, normal)
	}))
	defer s.Close()
	g := newGate(s.URL, s.Client())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if do(g, reqBase+"}").Code != 200 {
				t.Error("failure")
			}
		}()
	}
	wg.Wait()
	if g.counts[glm] < 3 || g.counts[deep] > 5 || g.peak[glm] != 3 || g.peak[deep] > 2 || g.deferred == 0 || g.n != 0 || g.active != [3]int{} {
		t.Fatal(g.snapshot())
	}
}
