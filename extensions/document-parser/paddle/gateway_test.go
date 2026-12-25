package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestClient(t *testing.T) {
	d := t.TempDir()
	os.WriteFile(d+"/key", []byte("dummy-token-for-testing"), 0600)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer dummy-token-for-testing" {
			t.Error("credential forwarding")
		}
		if r.URL.Path == "/v1/gateway/health" {
			io.WriteString(w, `{"data":[{"id":"paddleocr-vl","health":{"status":"listed"}}]}`)
			return
		}
		var v map[string]any
		if r.URL.Path != ocrAPI || json.NewDecoder(r.Body).Decode(&v) != nil || v["model"] != modelID || v["file"] != "JVBERi0x" || v["visualize"] != false {
			t.Error("payload")
		}
		io.WriteString(w, `{"errorCode":0}`)
	}))
	defer up.Close()
	g := gateway{up.URL, d, up.Client(), make(chan struct{}, 1), nil}
	for _, method := range []string{"GET", "POST"} {
		r := httptest.NewRequest(method, layout, strings.NewReader(`{"file":"JVBERi0x","fileType":0,"visualize":false}`))
		r.Header.Set("Authorization", "Bearer untrusted")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
}
