package main

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestStage(t *testing.T) {
	for _, q := range []struct {
		input  string
		reason bool
		brief  bool
	}{
		{"请计算总数，直接给结论", true, false}, {"Sort by rank. Answer only", true, true}, {"4 × 8 只输出结果", true, true}, {"写一首诗", false, false}, {"仅返回这段 XML 代码", false, false}, {"仅返回这个编号", false, true},
	} {
		b, _ := json.Marshal(q.input)
		a, c := intent(b)
		if a != q.reason || c != q.brief {
			t.Fatal(q)
		}
	}
	b := []byte(`{"model":"wk-auto","messages":[{"role":"user","content":"比较两地工业产值的增速"}],"chat_template_kwargs":{"enable_thinking":false}}`)
	j, _ := classify(b)
	g := newGate("", nil)
	if g.choose(j, load{}, -1) != deep || g.reasoned[deep] != 1 {
		t.Fatal()
	}
	p, e := adapt(b, j)
	if e != nil || strings.Contains(string(p), "enable_thinking") {
		t.Fatal("not native")
	}
}
func TestSeparation(t *testing.T) {
	c := func(x string) string { return strings.Replace(part, "OK", x, 1) }
	for _, test := range []struct {
		v      string
		change bool
	}{
		{sse(role, `{"choices":[{"index":0,"delta":{"reasoning_content":"trace"}}]}`, c("placeholder"), c("</think>answer"), stop, "[DONE]"), true},
		{sse(role, c("placeholder"), c("</thi"), c("nk>"), c("answer"), stop, "[DONE]"), true},
		{sse(role, c("placeholder</think>answer"), stop, "[DONE]"), true},
		{sse(role, c("placeholder"), stop, "[DONE]"), false},
		{sse(role, c("</think>"), stop, "[DONE]"), false},
		{sse(role, c("placeholder"), `{"choices":[{"delta":{"tool_calls":[{}]}}]}`, c("</think>answer"), stop, "[DONE]"), false},
		{sse(role, c("placeholder"), `{"error":{}}`, c("</think>answer"), stop, "[DONE]"), false},
	} {
		r, b := separate(strings.NewReader(test.v))
		out, _ := io.ReadAll(r)
		if b != test.change {
			t.Fatal(b)
		}
		if b {
			if strings.Contains(string(out), "placeholder") || strings.Contains(string(out), "think") || strings.Count(string(out), "answer") != 1 || !strings.Contains(string(out), "[DONE]") {
				t.Fatal("bad separation")
			}
		} else if string(out) != test.v {
			t.Fatal("pass through")
		}
	}
}
