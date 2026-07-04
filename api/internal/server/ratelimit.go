package server

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"
)

// allowRate reports whether another request under `key` fits within limit per
// window, backed by Redis (INCR + EXPIRE). It fails open if Redis is
// unavailable so a cache outage degrades to no limiting rather than an outage.
func (s *Server) allowRate(ctx context.Context, key string, limit int, window time.Duration) bool {
	count, err := s.rdb.Incr(ctx, key).Result()
	if err != nil {
		s.log.Warn("rate limit unavailable", slog.Any("err", err))
		return true
	}
	if count == 1 {
		s.rdb.Expire(ctx, key, window)
	}
	return count <= int64(limit)
}

// rateLimitBy returns middleware allowing up to `limit` requests per key
// within `window` (see allowRate for the backing mechanics).
func (s *Server) rateLimitBy(limit int, window time.Duration, keyFn func(*http.Request) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := fmt.Sprintf("rl:%s:%s", r.URL.Path, keyFn(r))
			if !s.allowRate(r.Context(), key, limit, window) {
				w.Header().Set("Retry-After", strconv.Itoa(int(window.Seconds())))
				writeError(w, http.StatusTooManyRequests, "too many requests, please slow down")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// rateLimit limits by client IP, for unauthenticated routes.
func (s *Server) rateLimit(limit int, window time.Duration) func(http.Handler) http.Handler {
	return s.rateLimitBy(limit, window, func(r *http.Request) string { return clientIP(r) })
}

// userRateLimit limits by authenticated user id, for expensive authed routes.
func (s *Server) userRateLimit(limit int, window time.Duration) func(http.Handler) http.Handler {
	return s.rateLimitBy(limit, window, func(r *http.Request) string { return userIDFrom(r.Context()) })
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
