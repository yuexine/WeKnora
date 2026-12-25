// The WeKnora client uses the authenticated model gateway. The model host
// verifies its pinned gateway peer before talking to the local PaddleX API.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/Tencent/WeKnora/extensions/document-parser/internal/config"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const layout = "/layout-parsing"

var maxBody = config.MB("WK_OCR_WIRE_MB", 64)
var local = config.Value("OCR_LOCAL_URL", "http://127.0.0.1:8880")

type bridge struct {
	upstream string
	client   *http.Client
	native   bool
	slots    chan struct{}
	policy   *gate
	decode   sync.Mutex
}

func validate(body []byte) bool {
	var p struct {
		File     string
		FileType *int
	}
	if json.Unmarshal(body, &p) != nil || p.FileType == nil || (*p.FileType != 0 && *p.FileType != 1) || p.File == "" || strings.Contains(p.File, ":") {
		return false
	}
	n, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, strings.NewReader(p.File)))
	if err != nil || n == 0 {
		return false
	}
	if *p.FileType == 0 && !strings.HasPrefix(p.File, "JVBERi0") && !strings.HasPrefix(p.File, "JVBERi") {
		return false
	}
	// PaddleX accepts a URL in 'file'. Reject duplicate keys or alternate case.
	dec := json.NewDecoder(bytes.NewReader(body))
	if _, err := dec.Token(); err != nil {
		return false
	}
	seen := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return false
		}
		if strings.EqualFold(key.(string), "file") {
			if seen || key != "file" {
				return false
			}
			seen = true
		}
		var raw json.RawMessage
		if dec.Decode(&raw) != nil {
			return false
		}
	}
	return seen
}
func (b *bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	listing := false
	if b.native && r.TLS != nil {
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		if ip == gatewayIP {
			switch {
			case r.Method == "HEAD" && r.URL.Path == ocrAPI && r.URL.RawQuery == "" && b.policy != nil:
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("X-OCR-Limit", fmt.Sprint(b.policy.limit(r.Context())))
				w.WriteHeader(204)
				return
			case r.URL.Path == "/v1/models" && r.Method == "GET":
				listing = true
				r.URL.Path = "/health"
			case r.URL.Path == ocrAPI && r.Method == "POST":
				r.URL.Path = layout
			default:
				http.NotFound(w, r)
				return
			}
		} else if !legacyEnabled() {
			http.Error(w, "peer retired", 403)
			return
		}
	}
	if (r.URL.Path != layout && r.URL.Path != "/health") || r.URL.RawQuery != "" || r.URL.IsAbs() {
		http.NotFound(w, r)
		return
	}
	var input io.Reader
	dest := "/health"
	if r.Method == "POST" && r.URL.Path == layout {
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if media != "application/json" {
			http.Error(w, "expected application/json", 415)
			return
		}
		if r.ContentLength > maxBody {
			http.Error(w, "payload over 64 MiB", 413)
			return
		}
		select {
		case b.slots <- struct{}{}:
			defer func() { <-b.slots }()
		case <-r.Context().Done():
			return
		case <-time.After(700 * time.Second):
			http.Error(w, "OCR queue timeout", 503)
			return
		}
		dest = layout
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		input = r.Body
		if b.native {
			var body []byte
			var err error
			if r.ContentLength >= 0 {
				body = make([]byte, int(r.ContentLength))
				_, err = io.ReadFull(r.Body, body)
			} else {
				body, err = io.ReadAll(r.Body)
			}
			if err != nil {
				http.Error(w, "request read failed", 400)
				return
			}
			b.decode.Lock()
			valid := validate(body)
			b.decode.Unlock()
			if !valid {
				http.Error(w, "expected inline file", 400)
				return
			}
			input = bytes.NewReader(body)
			if b.policy != nil {
				wc, stop := context.WithTimeout(r.Context(), 620*time.Second)
				release, ok := b.policy.enter(wc)
				stop()
				if !ok {
					http.Error(w, "OCR admission timeout", 503)
					return
				}
				defer release()
			}
		}
	} else if r.Method != "GET" {
		http.Error(w, "method not allowed", 405)
		return
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 170*time.Second)
	defer cancel()
	q, err := http.NewRequestWithContext(ctx, r.Method, b.upstream+dest, input)
	if err != nil {
		http.Error(w, "configuration error", 500)
		return
	}
	if input != nil {
		q.Header.Set("Content-Type", "application/json")
		if r.ContentLength >= 0 {
			q.ContentLength = r.ContentLength
		}
	}
	resp, err := b.client.Do(q)
	if err != nil {
		log.Printf("upstream unavailable: %v", err)
		http.Error(w, "OCR upstream unavailable", 502)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		log.Printf("%s status=%d", dest, resp.StatusCode)
		http.Error(w, "OCR upstream returned error", 502)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if listing {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		io.WriteString(w, `{"object":"list","data":[{"id":"PaddleOCR-VL-1.6-0.9B","object":"model"}]}`)
		return
	}
	n, err := io.Copy(w, resp.Body)
	if dest == layout {
		log.Printf("layout status=%d bytes=%d duration=%v complete=%t", resp.StatusCode, n, time.Since(start).Round(time.Millisecond), err == nil)
	}
}

type fromOnly struct {
	net.Listener
	source string
	extra  string
}

func (l fromOnly) Accept() (net.Conn, error) {
	for {
		c, e := l.Listener.Accept()
		if e != nil {
			return nil, e
		}
		ip, _, _ := net.SplitHostPort(c.RemoteAddr().String())
		if ip == l.source || ip == l.extra && legacyEnabled() {
			return c, nil
		}
		c.Close()
	}
}
func legacyEnabled() bool {
	_, err := os.Stat("/opt/wk-paddle/allow-legacy")
	return err == nil
}
func main() {
	if len(os.Args) == 2 && os.Args[1] == "check" {
		c := http.Client{Timeout: 5 * time.Second}
		r, e := c.Get("http://127.0.0.1:8881/health")
		if e != nil || r.StatusCode != 200 {
			os.Exit(1)
		}
		r.Body.Close()
		return
	}
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if os.Getenv("OCR_ROLE") == "gateway" {
		serveGateway(dir)
		return
	}
	key, err := tls.LoadX509KeyPair(filepath.Join(dir, "own.crt"), filepath.Join(dir, "own.key"))
	if err != nil {
		log.Fatal(err)
	}
	peer, err := os.ReadFile(filepath.Join(dir, "peer.crt"))
	if err != nil {
		log.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(peer) {
		log.Fatal("missing peer certificate")
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{key}}
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: 6 * time.Second}).DialContext, TLSHandshakeTimeout: 6 * time.Second, DisableCompression: true, IdleConnTimeout: 20 * time.Second}
	b := &bridge{client: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, slots: make(chan struct{}, 2), policy: newGate(localLimit, 100*time.Millisecond)}
	listen := ":8881"
	src := os.Getenv("OCR_PEER_IP")
	if net.ParseIP(src) == nil {
		log.Fatal("missing peer IP")
	}
	if os.Getenv("OCR_ROLE") != "native" || net.ParseIP(gatewayIP) == nil {
		log.Fatal("bad native peer configuration")
	}
	listen = config.Value("OCR_LISTEN", listen)
	b.upstream = local
	b.native = true
	cfg.ClientAuth = tls.RequireAndVerifyClientCert
	cfg.SessionTicketsDisabled = true
	cert, err := os.ReadFile(filepath.Join(dir, "gateway.crt"))
	gatewayRoots := x509.NewCertPool()
	if err != nil || !gatewayRoots.AppendCertsFromPEM(cert) {
		log.Fatal("missing gateway peer")
	}
	cfg.ClientCAs = gatewayRoots
	legacy := cfg.Clone()
	legacy.ClientCAs = roots
	cfg.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		ip, _, _ := net.SplitHostPort(hello.Conn.RemoteAddr().String())
		if ip == src && legacyEnabled() {
			return legacy, nil
		}
		if ip != gatewayIP {
			return nil, fmt.Errorf("unknown peer")
		}
		return nil, nil
	}
	server := &http.Server{Handler: b, ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 860 * time.Second, WriteTimeout: 960 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	listener, err := net.Listen("tcp4", listen)
	if err != nil {
		log.Fatal(err)
	}
	if b.native {
		listener = tls.NewListener(fromOnly{listener, gatewayIP, src}, cfg)
	}
	fmt.Println("PaddleOCR bridge ready", listen)
	log.Fatal(server.Serve(listener))
}
