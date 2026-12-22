// Package config reads model aliases and service origins at startup.
package config

import (
	"net/url"
	"os"
	"strings"
)

func Value(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// Origin deliberately rejects userinfo, path prefixes, queries and fragments.
// The scheduler passes the caller's Authorization header to these services.
func Origin(key, fallback string, requireTLS bool) *url.URL {
	u, err := url.Parse(Value(key, fallback))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" ||
		u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") ||
		(u.Scheme != "https" && (requireTLS || u.Scheme != "http")) {
		panic("invalid origin for " + key)
	}
	u.Path = ""
	return u
}
