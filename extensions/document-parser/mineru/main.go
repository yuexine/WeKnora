// MinerU-only relay. No caller-provided URL, authorization, cookies or redirect is forwarded.
package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Tencent/WeKnora/extensions/document-parser/internal/config"
	"github.com/lib/pq"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

var upstream = config.Gateway()
var host = config.Value("WK_MINERU_HOST", "wk-mineru:8876")
var app = config.Value("WK_APP_HOST", "app")

var tokenRE = regexp.MustCompile("^Bearer " + regexp.QuoteMeta(config.Value("WK_MINERU_TOKEN_PREFIX", "wkm_")) + "[0-9a-f]{64}$")
var jobRE = regexp.MustCompile("^/v1/tasks/(job_[0-9a-f]{24})(/cancel|/uploads/(file-[0-9a-f]{24}))?$")
var resultRE = regexp.MustCompile("^/v1/files/(file-[0-9a-f]{24})/content$")

type relay struct {
	client    *http.Client
	gateway   func() string
	authorize func(context.Context, string) (bool, error)
	peer      func(context.Context, string) bool
	s         *scheduler
	busy      chan struct{}
}

func reject(w http.ResponseWriter, n int) { http.Error(w, http.StatusText(n), n) }

func (r *relay) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if q.Host != host || q.URL.IsAbs() || q.RequestURI != q.URL.Path || q.Header.Get("Content-Encoding") != "" || len(q.Header.Values("Authorization")) != 1 {
		reject(w, 400)
		return
	}
	auth := q.Header.Get("Authorization")
	if !tokenRE.MatchString(auth) || !r.peer(q.Context(), q.RemoteAddr) {
		reject(w, 403)
		return
	}
	h := sha256.Sum256([]byte(strings.TrimPrefix(auth, "Bearer ")))
	owner := hex.EncodeToString(h[:])
	p := q.URL.Path
	job, download := jobRE.FindStringSubmatch(p), resultRE.FindStringSubmatch(p)
	create := p == "/v1/tasks"
	var method string
	var limit int64
	switch {
	case p == "/v1/health", p == "/v1/usage", download != nil:
		method = "GET"
	case create:
		method = "POST"

		limit = 16 << 10
	case job != nil:
		switch {
		case job[2] == "":
			method = "GET"
		case job[2] == "/cancel":
			method = "POST"
		default:
			method = "PUT"

			limit = maxDoc
		}
	default:
		reject(w, 404)
		return
	}
	if method == "PUT" && q.ContentLength > maxDoc {
		reject(w, 413)
		return
	}
	if method != q.Method || q.ContentLength < 0 || q.ContentLength > limit || limit > 0 && q.ContentLength == 0 {
		reject(w, 400)
		return
	}
	select {
	case r.busy <- struct{}{}:
		defer func() { <-r.busy }()
	default:
		reject(w, 429)
		return
	}
	ctx, cancel := context.WithTimeout(q.Context(), 3*time.Second)
	ok, err := r.authorize(ctx, owner)
	cancel()
	if err != nil {
		reject(w, 503)
		return
	}
	if !ok {
		reject(w, 403)
		return
	}
	if create || job != nil || download != nil {
		r.serveTask(w, q, owner, job, download)
		return
	}
	resp, err := r.send(q.Context(), "GET", p, nil, nil, 0, 0)
	if err != nil {
		reject(w, 502)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		reject(w, 502)
		return
	}
	// PingMinerU requires GET /v1/usage. Authenticate upstream but never expose shared metering.
	if p == "/v1/usage" {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 65536))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil || len(raw) > 65536 || strings.Contains(string(raw), r.gateway()) {
		reject(w, 502)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if p == "/v1/health" {
		var health struct {
			Status   string `json:"status"`
			Version  string `json:"version"`
			Features struct {
				Formats []string `json:"task_output_formats"`
			} `json:"features"`
		}
		if json.Unmarshal(raw, &health) != nil || health.Status != "ok" || len(health.Features.Formats) == 0 || health.Features.Formats[0] != "default" {
			reject(w, 502)
			return
		}
		_ = json.NewEncoder(w).Encode(health)
		return
	}
	reject(w, 404)
}
func read(path string) string {
	b, e := os.ReadFile(path)
	if e != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
func gw() string {
	v := read("/auth/gateway")
	if len(v) < 16 || strings.ContainsAny(v, " \r\n\t") {
		return ""
	}
	return v
}
func appPeer(ctx context.Context, addr string) bool {
	ip, _, e := net.SplitHostPort(addr)
	if e != nil {
		return false
	}
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(c, "ip4", app)
	if err == nil {
		for _, v := range ips {
			if v.String() == ip {
				return true
			}
		}
	}
	return false
}
func main() {
	dsn := read("/auth/database")
	ca := x509.NewCertPool()
	if gw() == "" || dsn == "" || !ca.AppendCertsFromPEM([]byte(read("/auth/ca.crt"))) {
		log.Fatal("private mount check failed")
	}
	db, e := sql.Open("postgres", dsn)
	if e != nil {
		log.Fatal("database configuration error")
	}
	defer db.Close()
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)
	schema := pq.QuoteIdentifier(config.Value("WK_MINERU_SCHEMA", "wk_mineru"))
	verify := func(ctx context.Context, digest string) (bool, error) {
		var ok bool
		err := db.QueryRowContext(ctx, "select exists(select 1 from "+schema+".active where digest=$1)", digest).Scan(&ok)
		return ok, err
	}
	if len(os.Args) > 1 && os.Args[1] == "check" {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if _, err := verify(ctx, ""); err != nil {
			os.Exit(1)
		}
		conn, err := net.DialTimeout("tcp4", host, 2*time.Second)
		if err != nil {
			os.Exit(1)
		}
		conn.Close()
		return
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca, MinVersion: tls.VersionTLS12}, DisableCompression: true, MaxIdleConnsPerHost: 8, TLSHandshakeTimeout: 6 * time.Second, IdleConnTimeout: 40 * time.Second, ResponseHeaderTimeout: 145 * time.Second}
	r := &relay{client: &http.Client{Transport: transport, Timeout: 305 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect denied") }}, gateway: gw, authorize: verify, peer: appPeer, busy: make(chan struct{}, 24)}
	r.start("/spool", time.Duration(config.Int("WK_MINERU_BACKOFF_MS", 3000, 60000))*time.Millisecond, time.Duration(config.Int("WK_MINERU_POLL_MS", 2000, 60000))*time.Millisecond)
	r.workers(context.Background())
	s := &http.Server{Handler: r, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 305 * time.Second, WriteTimeout: 330 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 16384, ErrorLog: log.New(io.Discard, "", 0)}
	ln, err := net.Listen("tcp4", host)
	if err != nil {
		log.Fatal("cannot bind internal address")
	}
	log.Printf("mineru relay ready queue=%d workers=%d upload=%d result=%d", maxOutstanding, workerCount, maxDoc, maxResult)
	if s.Serve(ln) != nil {
		log.Fatal("relay stopped")
	}
}
