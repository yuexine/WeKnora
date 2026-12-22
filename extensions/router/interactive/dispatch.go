package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"
)

// Workers return a fresh signal when a generation finishes. Refresh the
// shared physical lanes periodically to observe other, pinned clients.
func (g *gate) pick(ctx context.Context, j *job, avoid int) int {
	j.expired = false
	budget := 950 * time.Millisecond
	if j.reason {
		budget = 1350 * time.Millisecond
	}
	if avoid >= 0 {
		budget = 650 * time.Millisecond
	}
	start := time.Now()
	waited := false
	for {
		g.mu.Lock()
		wake := g.notify
		g.mu.Unlock()
		var v load
		if !j.fixed {
			v = g.observe(ctx)
		}
		if ctx.Err() != nil {
			g.mu.Lock()
			g.canceled++
			g.mu.Unlock()
			return -1
		}
		left := budget - time.Since(start)
		j.expired = left <= 0
		id := g.choose(j, v, avoid)
		if id >= 0 {
			if waited {
				g.mu.Lock()
				ms := int(time.Since(start).Milliseconds())
				g.waitMs += ms
				g.waitMax = max(ms, g.waitMax)
				if j.expired {
					g.deadline++
				}
				g.mu.Unlock()
			}
			return id
		}
		if !waited {
			g.mu.Lock()
			g.deferred++
			g.mu.Unlock()
			waited = true
		}
		select {
		case <-ctx.Done():
			g.mu.Lock()
			g.canceled++
			g.mu.Unlock()
			return -1
		case <-wake:
		case <-time.After(min(left, 100*time.Millisecond)):
		}
	}
}
func mentionsPunctuation(q string) bool {
	for _, s := range []string{"标点", "符号", "句号", "逗号", "问号", "感叹号", "省略号", "punctuation", "period", "ellipsis", "symbol"} {
		if strings.Contains(strings.ToLower(q), s) {
			return true
		}
	}
	return false
}

func (w *streamWriter) track(p []byte) {
	// Only parse complete, successfully written SSE lines. Do not retain
	// generated text beyond this request or buffer a large event.
	if w.stop {
		return
	}
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		n := len(p)
		if i >= 0 {
			n = i
		}
		if len(w.tail)+n <= 8192 {
			w.tail = append(w.tail, p[:n]...)
		} else {
			w.tail = []byte{'!'}
		}
		if i < 0 {
			return
		}
		b := bytes.TrimSpace(w.tail)
		if bytes.HasPrefix(b, []byte("data:")) && bytes.Contains(b, []byte("finish_reason")) {
			var item struct {
				Choices []struct {
					Reason string `json:"finish_reason"`
				} `json:"choices"`
			}
			if json.Unmarshal(bytes.TrimSpace(b[5:]), &item) == nil && len(item.Choices) == 1 && item.Choices[0].Reason == "stop" {
				w.stop = true
				w.tail = nil
				return
			}
		}
		w.tail = w.tail[:0]
		p = p[n+1:]
	}
}

// Only for the dedicated Wiki alias. Leave candidate extraction, JSON,
// references, continuations, user text and original output budgets intact.
func guidePage(f map[string]json.RawMessage) bool {
	const prefix = "You are a wiki editor tasked with updating an existing wiki page."
	const note = "\nFor long repetitive sources, consolidate duplicate statements on this topic. State each identical rule once. Preserve all distinct facts, qualifying conditions, names, numbers, exceptions, links and prior valid content required by the original rules. Follow the requested output format, then stop. Do not repeat a completed section."
	var msgs []map[string]json.RawMessage
	if len(f["messages"]) < 12000 || json.Unmarshal(f["messages"], &msgs) != nil || len(msgs) < 2 {
		return false
	}
	first := msgs[0]
	var content, role string
	if json.Unmarshal(first["role"], &role) != nil || role != "system" || json.Unmarshal(first["content"], &content) != nil || !strings.HasPrefix(strings.TrimSpace(content), prefix) || strings.Contains(content, note) {
		return false
	}
	first["content"], _ = json.Marshal(content + note)
	f["messages"], _ = json.Marshal(msgs)
	return true
}
