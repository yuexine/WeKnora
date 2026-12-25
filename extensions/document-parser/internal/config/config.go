package config

import (
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

func Value(name, fallback string) string {
	if s := strings.TrimSpace(os.Getenv(name)); s != "" {
		return s
	}
	return fallback
}
func Gateway() string {
	s := Value("WK_GATEWAY_URL", "https://gateway.invalid")
	u, e := url.Parse(s)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		panic("invalid WK_GATEWAY_URL")
	}
	return "https://" + u.Host
}
func Int(name string, fallback, max int) int {
	n, e := strconv.Atoi(Value(name, strconv.Itoa(fallback)))
	if e != nil || n < 1 || n > max {
		panic("invalid " + name)
	}
	return n
}
func MB(name string, fallback int) int64 { return int64(Int(name, fallback, 65536)) << 20 }
func Budget(key string) time.Duration {
	d, e := time.ParseDuration(Value(key, "1000s"))
	if e != nil || d < time.Minute || d > 24*time.Hour {
		panic("invalid " + key)
	}
	return d - d/100
}
