package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

const prefixLimit = 65536

type response struct {
	Error   json.RawMessage `json:"error"`
	Choices []struct {
		Index   int            `json:"index"`
		Finish  string         `json:"finish_reason"`
		Delta   map[string]any `json:"delta"`
		Message map[string]any `json:"message"`
		Text    string         `json:"text"`
	} `json:"choices"`
	Usage struct {
		Tokens int `json:"completion_tokens"`
	} `json:"usage"`
}

// Require an unambiguous, terminal, empty success before any bytes escape.
// Unknown fields, tools, refusals, partial streams and reasoning pass unchanged.
func blank(v map[string]any) bool {
	if v == nil {
		return false
	}
	for k, value := range v {
		if value == nil {
			continue
		}
		switch k {
		case "role":
			if value != "assistant" {
				return false
			}
		case "content", "reasoning_content", "reasoning":
			s, ok := value.(string)
			if !ok || strings.TrimSpace(s) != "" {
				return false
			}
		case "tool_calls":
			if a, ok := value.([]any); !ok || len(a) != 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}
func inspect(src io.Reader, stream bool) (io.Reader, bool, bool) {
	r, e, b, _ := examine(src, stream, false)
	return r, e, b
}

func examine(src io.Reader, stream, allowSingle bool) (io.Reader, bool, bool, bool) {
	var symbol string
	candidate := func(msg map[string]any) bool {
		if blank(msg) {
			return true
		}
		if !allowSingle || !stream || symbol != "" {
			return false
		}
		text, ok := msg["content"].(string)
		if !ok {
			return false
		}
		switch strings.TrimSpace(text) {
		case "。", "，", "…", "...", "……", ".", ",":
			msg["content"] = ""
			if blank(msg) {
				symbol = text
				return true
			}
		}
		return false
	}
	if !stream {
		data, err := io.ReadAll(io.LimitReader(src, prefixLimit+1))
		var z response
		maybe := err == nil && len(data) <= prefixLimit && json.Unmarshal(data, &z) == nil && len(z.Error) == 0 && len(z.Choices) == 1
		if maybe {
			c := z.Choices[0]
			maybe = c.Index == 0 && c.Finish == "stop" && c.Text == "" && c.Delta == nil && blank(c.Message)
		}
		return io.MultiReader(bytes.NewReader(data), src), maybe, len(data) > prefixLimit, false
	}
	r := bufio.NewReaderSize(src, 8192)
	var seen bytes.Buffer
	terminated := false
	for seen.Len() < prefixLimit {
		b, e := r.ReadSlice('\n')
		seen.Write(b)
		if e != nil {
			break
		}
		b = bytes.TrimSpace(b)
		if len(b) == 0 || b[0] == ':' {
			continue
		}
		if !bytes.HasPrefix(b, []byte("data:")) {
			break
		}
		data := bytes.TrimSpace(b[5:])
		if string(data) == "[DONE]" {
			if terminated {
				return nil, true, false, symbol != ""
			}
			break
		}
		var z response
		if json.Unmarshal(data, &z) != nil || len(z.Error) > 0 {
			break
		}
		if len(z.Choices) == 0 && terminated && bytes.Contains(data, []byte(`"usage"`)) {
			continue
		}
		if len(z.Choices) != 1 || terminated {
			break
		}
		c := z.Choices[0]
		if c.Index != 0 || c.Text != "" || c.Message != nil || !candidate(c.Delta) {
			break
		}
		if c.Finish == "stop" {
			terminated = true
		} else if c.Finish != "" {
			break
		}
	}
	return io.MultiReader(bytes.NewReader(seen.Bytes()), r), false, seen.Len() >= prefixLimit, false
}
