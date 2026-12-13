package api

import (
	"compress/gzip"
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/Resinat/Resin/internal/metrics"
	"github.com/Resinat/Resin/internal/service"
)

// HandleMetricsExposition returns a handler for GET /metrics that renders the
// in-memory metrics in the Prometheus text exposition format.
//
// An empty token list disables authentication; otherwise a Bearer token from
// the list is required.
func HandleMetricsExposition(mgr *metrics.Manager, info service.SystemInfo, tokens []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			WriteError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
			return
		}

		if !authorizeMetricsRequest(r, tokens) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="resin-metrics"`)
			WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "invalid or missing bearer token")
			return
		}

		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")

		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}

		promInfo := metrics.PromInfo{
			Version:   info.Version,
			Commit:    info.GitCommit,
			StartedAt: info.StartedAt,
		}

		if acceptsGzip(r) {
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			defer func() { _ = gz.Close() }()
			// The response has already started streaming, so write errors can
			// only end the scrape early.
			_ = mgr.WritePrometheus(gz, promInfo)
			return
		}

		_ = mgr.WritePrometheus(w, promInfo)
	})
}

func authorizeMetricsRequest(r *http.Request, tokens []string) bool {
	if len(tokens) == 0 {
		return true
	}

	header := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "Bearer "
	if len(header) < len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return false
	}

	presented := strings.TrimSpace(header[len(prefix):])
	if presented == "" {
		return false
	}

	matched := false
	for _, token := range tokens {
		if token == "" {
			continue
		}
		// Compare every candidate to keep the timing independent of position.
		if subtle.ConstantTimeCompare([]byte(presented), []byte(token)) == 1 {
			matched = true
		}
	}
	return matched
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		encoding := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
		if strings.EqualFold(encoding, "gzip") {
			return true
		}
	}
	return false
}
