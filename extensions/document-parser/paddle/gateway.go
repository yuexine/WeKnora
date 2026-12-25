package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"github.com/Tencent/WeKnora/extensions/document-parser/internal/config"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var gatewayIP = os.Getenv("OCR_GATEWAY_IP")

const ocrAPI = "/v1/ocr/layout-parsing"

var modelID = config.Value("WK_OCR_MODEL", "paddleocr-vl")
var selector = func() string { b, _ := json.Marshal(modelID); return "{\"model\":" + string(b) + "," }()

type gateway struct {
	base, dir string
	client    *http.Client
	slots     chan struct{}
	policy    *gate
}

func (g gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == taskRoute {
		g.document(w, r, "/spool")
		return
	}
	if r.URL.IsAbs() || r.URL.RawQuery != "" || r.URL.RawPath != "" || (r.URL.Path != layout && r.URL.Path != "/health") {
		http.NotFound(w, r)
		return
	}
	started := time.Now()
	var release func()
	path := "/v1/gateway/health"
	var data []byte
	wait := 5 * time.Second
	if r.Method == "POST" && r.URL.Path == layout {
		typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if typ != "application/json" || r.Header.Get("Content-Encoding") != "" {
			http.Error(w, "expected JSON", 415)
			return
		}
		if r.ContentLength < 2 || r.ContentLength > maxBody {
			http.Error(w, "invalid size", 413)
			return
		}
		select {
		case g.slots <- struct{}{}:
			defer func() { <-g.slots }()
		case <-r.Context().Done():
			return
		case <-time.After(650 * time.Second):
			http.Error(w, "busy", 503)
			return
		}
		// The trusted batch adapter serializes a JSON object. The gateway rejects
		// duplicate selectors and validates all file bytes before inference.
		data = make([]byte, int(r.ContentLength)+len(selector)-1)
		if _, err := io.ReadFull(r.Body, data[len(selector)-1:]); err != nil || data[len(selector)-1] != '{' {
			http.Error(w, "invalid body", 400)
			return
		}
		copy(data, selector)
		path = ocrAPI
		if g.policy != nil {
			wc, stop := context.WithDeadline(r.Context(), started.Add(660*time.Second))
			var ok bool
			release, ok = g.policy.enter(wc)
			stop()
			if !ok {
				http.Error(w, "OCR queue timeout", 503)
				return
			}
			defer func() {
				if release != nil {
					release()
				}
			}()
		}
		wait = time.Until(started.Add(850 * time.Second))
	} else if r.Method != "GET" {
		http.Error(w, "method not allowed", 405)
		return
	}
	key, err := os.ReadFile(filepath.Join(g.dir, "key"))
	if err != nil || len(key) < 16 {
		http.Error(w, "gateway credentials unavailable", 503)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	start := time.Now()
	for attempt := 0; ; attempt++ {
		if attempt > 0 && g.policy != nil {
			release()
			wc, stop := context.WithDeadline(ctx, started.Add(660*time.Second))
			var ok bool
			release, ok = g.policy.enter(wc)
			stop()
			if !ok {
				http.Error(w, "gateway queue timeout", 503)
				return
			}
		}
		q, err := http.NewRequestWithContext(ctx, r.Method, g.base+path, bytes.NewReader(data))
		if err != nil {
			http.Error(w, "bad gateway", 502)
			return
		}
		q.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(key)))
		if data != nil {
			q.Header.Set("Content-Type", "application/json")
		}
		resp, e := g.client.Do(q)
		if e != nil {
			http.Error(w, "gateway unavailable", 502)
			return
		}
		if data != nil && resp.StatusCode == 429 && resp.Header.Get("Retry-After") == "3" && time.Since(started) < 655*time.Second {
			resp.Body.Close()
			select {
			case <-ctx.Done():
				http.Error(w, "gateway wait timeout", 503)
				return
			case <-time.After(3100 * time.Millisecond):
				continue
			}
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			log.Printf("gateway status=%d", resp.StatusCode)
			http.Error(w, "OCR unavailable", 502)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if data == nil {
			var info struct {
				Data []struct {
					ID     string
					Health struct{ Status string }
				}
			}
			if json.NewDecoder(io.LimitReader(resp.Body, 128<<10)).Decode(&info) == nil {
				for _, item := range info.Data {
					if item.ID == modelID && item.Health.Status == "listed" {
						io.WriteString(w, `{"status":"healthy"}`)
						return
					}
				}
			}
			http.Error(w, "OCR unavailable", 503)
			return
		}
		n, e := io.Copy(w, resp.Body)
		log.Printf("gateway model=%s request=%s status=%d bytes=%d duration=%v complete=%t", modelID, resp.Header.Get("X-Request-ID"), resp.StatusCode, n, time.Since(start).Round(time.Millisecond), e == nil)
		return
	}
}
func serveGateway(dir string) {
	ca, e := os.ReadFile(filepath.Join(dir, "ca.crt"))
	roots := x509.NewCertPool()
	if e != nil || !roots.AppendCertsFromPEM(ca) {
		log.Fatal("missing gateway CA")
	}
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots}, DisableCompression: true, TLSHandshakeTimeout: 5 * time.Second, IdleConnTimeout: 45 * time.Second}
	g := gateway{config.Gateway(), dir, &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, make(chan struct{}, 2), nil}
	g.policy = newGate(remoteLimit(g.base, g.dir, g.client), 600*time.Millisecond)
	s := http.Server{Addr: ":8881", Handler: g, ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 860 * time.Second, WriteTimeout: taskBudget + time.Minute, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	log.Fatal(s.ListenAndServe())
}
