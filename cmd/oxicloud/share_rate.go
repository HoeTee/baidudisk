package main

import (
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

type passwordWindow struct {
	expires  time.Time
	requests int
}

func sharePasswordRateLimit(next http.Handler, requests int, window time.Duration) http.Handler {
	peers := make(map[string]passwordWindow)
	nextCleanup := time.Now()
	var mu sync.Mutex
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = "unknown"
		}
		now := time.Now()
		mu.Lock()
		if !nextCleanup.After(now) {
			for ip, bucket := range peers {
				if !bucket.expires.After(now) {
					delete(peers, ip)
				}
			}
			nextCleanup = now.Add(window)
		}
		bucket, present := peers[host]
		if !bucket.expires.After(now) {
			bucket = passwordWindow{expires: now.Add(window)}
		}
		allow := bucket.requests < requests && (present || len(peers) < 100_000)
		if allow {
			bucket.requests++
			peers[host] = bucket
		}
		mu.Unlock()
		if !allow {
			slog.Info("share verification throttled", "target", "audit", "event", "share.access_rejected", "reason", "verify_rate_limited")
			w.Header().Set("Retry-After", strconv.Itoa(int(time.Until(bucket.expires).Seconds())+1))
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "Too many password attempts", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}
