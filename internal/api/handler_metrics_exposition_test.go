package api

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resinat/Resin/internal/config"
	"github.com/Resinat/Resin/internal/service"
)

func newMetricsTestHandler(t *testing.T) http.Handler {
	t.Helper()
	info := service.SystemInfo{
		Version:   "1.2.3-test",
		GitCommit: "abc123",
		StartedAt: time.Now().Add(-time.Minute),
	}
	return HandleMetricsExposition(newTestMetricsManager(t), info, []string{"metrics-token", "admin-token"})
}

func newMetricsTestServer(t *testing.T, metricsEnabled bool) (*Server, string) {
	t.Helper()
	runtimeCfg := &atomic.Pointer[config.RuntimeConfig]{}
	runtimeCfg.Store(config.NewDefaultRuntimeConfig())
	envCfg := &config.EnvConfig{
		ListenAddress:   "127.0.0.1",
		ResinPort:       2260,
		APIMaxBodyBytes: 1 << 20,
		AdminToken:      "test-admin-token",
		MetricsEnabled:  metricsEnabled,
		MetricsToken:    "metrics-token",
	}
	info := service.SystemInfo{
		Version:   "1.2.3-test",
		GitCommit: "abc123",
		StartedAt: time.Now(),
	}
	server := NewServer(0, "test-admin-token", info, runtimeCfg, envCfg, nil, 1<<20, nil, newTestMetricsManager(t))
	return server, "metrics-token"
}

func TestMetricsExpositionRequiresToken(t *testing.T) {
	handler := newMetricsTestHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("expected WWW-Authenticate header")
	}

	req = httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d, want 401", rec.Code)
	}
}

func TestMetricsExpositionAcceptsMetricsAndAdminTokens(t *testing.T) {
	handler := newMetricsTestHandler(t)

	for _, token := range []string{"metrics-token", "admin-token"} {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("token %s status = %d, want 200", token, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
			t.Fatalf("content-type = %q", ct)
		}
		if !strings.Contains(rec.Body.String(), "resin_build_info") {
			t.Fatal("exposition missing build info")
		}
	}
}

func TestMetricsExpositionGzip(t *testing.T) {
	handler := newMetricsTestHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer metrics-token")
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("content-encoding = %q, want gzip", rec.Header().Get("Content-Encoding"))
	}

	reader, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer reader.Close()
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	if !strings.Contains(string(body), "resin_requests_total") {
		t.Fatal("decompressed exposition missing request counter")
	}
}

func TestMetricsExpositionHeadAndMethodNotAllowed(t *testing.T) {
	handler := newMetricsTestHandler(t)

	req := httptest.NewRequest(http.MethodHead, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer metrics-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d, want 200", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatal("HEAD response must have an empty body")
	}

	req = httptest.NewRequest(http.MethodPost, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer metrics-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", rec.Code)
	}
}

func TestMetricsExpositionAnonymousWhenNoTokens(t *testing.T) {
	mgr := newTestMetricsManager(t)
	handler := HandleMetricsExposition(mgr, service.SystemInfo{Version: "dev"}, nil)

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 when no tokens are configured", rec.Code)
	}
}

func TestServerRegistersMetricsEndpoint(t *testing.T) {
	server, metricsToken := newMetricsTestServer(t, true)
	handler := server.Handler()

	for _, token := range []string{metricsToken, "test-admin-token"} {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("token %s status = %d, want 200", token, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", rec.Code)
	}
}

func TestServerMetricsEndpointDisabled(t *testing.T) {
	server, _ := newMetricsTestServer(t, false)
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer test-admin-token")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 when metrics are disabled", rec.Code)
	}
}
