package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"time"
	"unicode"
)

func has(q string, list ...string) bool {
	for _, v := range list {
		if strings.Contains(q, v) {
			return true
		}
	}
	return false
}
func intent(raw []byte) (bool, bool) {
	var q string
	if json.Unmarshal(raw, &q) != nil {
		var parts []struct{ Text string }
		if json.Unmarshal(raw, &parts) != nil {
			return false, false
		}
		for _, p := range parts {
			q += p.Text
		}
	}
	q = strings.ToLower(q)
	if len(q) > 6000 || has(q, "<think", "/think", "思考标签", "代码块", "xml", "html", "markdown", "正则表达式", "regex", "```") {
		return false, false
	}
	n := 0
	last := false
	for _, r := range q {
		d := unicode.IsDigit(r)
		if d && !last {
			n++
		}
		last = d
	}
	logic := has(q, "计算", "排序", "比较", "排列", "推断", "推理", "演算", "星期", "工作日", "日期推算", "周几", "多久", "合计", "总数", "总和", "相差", "增长率", "平均数", "均值", "中位数", "概率", "最大值", "最小值", "第几", "calculate", "compute", "arithmetic", "sort by", "rank by", "weekday", "compare", "percentage", "how many", "how much")
	math := n >= 2 && has(q, "加", "减", "乘", "除以", "多少", "一共", "总计", "实付", "剩余", "差额", "比例", "每个", "每件", "各有", " greater ", " less ", " total ", "+", "×", "÷", "*", "%", "- ", "/ ")
	concise := has(q, "只输出", "仅输出", "只需回答", "只需提供", "只回复", "仅回复", "只回答", "仅回答", "只需要", "直接回答", "只答", "仅答", "只返回", "仅返回", "只给出", "仅给出", "只要结果", "不要解释", "只写", "return only", "only output", "answer only", "reply only", "just the answer", "no explanation")
	return logic || math, concise
}

// On an explicitly requested short answer, some inference servers put the
// scratch prefix and an orphan </think> into content instead of a separate
// field. Only remove a complete protocol prefix before the first output.
// No partial streams, tools, code, refusals or unknown event types are rewritten.
func separate(src io.Reader) (io.Reader, bool) {
	r := bufio.NewReaderSize(src, 8192)
	var raw, body bytes.Buffer
	var frames [][]byte
	var cut = -1
	var cutoff int
	start := time.Now()
	replay := func() (io.Reader, bool) { return io.MultiReader(bytes.NewReader(raw.Bytes()), r), false }
	for raw.Len() < 128<<10 && body.Len() < 1800 && time.Since(start) < 5*time.Second {
		line, err := r.ReadSlice('\n')
		raw.Write(line)
		if err != nil {
			return replay()
		}
		b := bytes.TrimSpace(line)
		if len(b) == 0 || b[0] == ':' {
			continue
		}
		if !bytes.HasPrefix(b, []byte("data:")) {
			return replay()
		}
		payload := bytes.TrimSpace(b[5:])
		if bytes.Equal(payload, []byte("[DONE]")) {
			return replay()
		}
		var z response
		if json.Unmarshal(payload, &z) != nil || len(z.Error) > 0 && string(z.Error) != "null" || len(z.Choices) != 1 {
			return replay()
		}
		c := z.Choices[0]
		if c.Index != 0 || c.Message != nil || c.Text != "" || c.Delta == nil {
			return replay()
		}
		data, ok := c.Delta["content"].(string)
		if !ok && c.Delta["content"] != nil {
			return replay()
		}
		c.Delta["content"] = ""
		// A model can emit a normal reasoning field immediately before
		// switching to content. Preserve these fields in the original SSE.
		for _, k := range []string{"reasoning_content", "reasoning"} {
			if _, ok := c.Delta[k].(string); ok {
				delete(c.Delta, k)
			}
		}
		if !blank(c.Delta) {
			return replay()
		}
		body.WriteString(data)
		if bytes.Contains(body.Bytes(), []byte("```")) {
			return replay()
		}
		frames = append(frames, bytes.Clone(payload))
		if j := bytes.Index(body.Bytes(), []byte("</think>")); j >= 0 {
			cut = j + len("</think>")
			cutoff = len(frames)
			if len(bytes.TrimSpace(body.Bytes()[cut:])) > 0 {
				break
			}
		}
		if c.Finish != "" {
			return replay()
		}
	}
	if cut < 0 || len(bytes.TrimSpace(body.Bytes()[cut:])) == 0 {
		return replay()
	}
	var out bytes.Buffer
	for i, b := range frames {
		var f map[string]any
		if json.Unmarshal(b, &f) != nil {
			return replay()
		}
		choices, ok := f["choices"].([]any)
		if !ok || len(choices) != 1 {
			return replay()
		}
		entry, ok := choices[0].(map[string]any)
		if !ok {
			return replay()
		}
		d, ok := entry["delta"].(map[string]any)
		if !ok {
			return replay()
		}
		if i < cutoff-1 {
			delete(d, "content")
		} else {
			d["content"] = strings.TrimLeftFunc(string(body.Bytes()[cut:]), unicode.IsSpace)
		}
		enc, e := json.Marshal(f)
		if e != nil {
			return replay()
		}
		out.WriteString("data: ")
		out.Write(enc)
		out.WriteString("\n\n")
	}
	return io.MultiReader(bytes.NewReader(out.Bytes()), r), true
}
