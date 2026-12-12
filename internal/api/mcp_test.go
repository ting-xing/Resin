package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Resinat/Resin/internal/service"
)

const mcpTestToken = "test-admin-token"

func mcpPost(t *testing.T, handler http.Handler, body string, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeMCPResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v (body=%s)", err, rec.Body.String())
	}
	return payload
}

func TestMCPRequiresAdminToken(t *testing.T) {
	server := newTestServer()
	handler := server.Handler()

	rec := mcpPost(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("expected WWW-Authenticate header")
	}

	rec = mcpPost(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "wrong-token")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d, want 401", rec.Code)
	}

	rec = mcpPost(t, handler, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, mcpTestToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid token status = %d, want 200", rec.Code)
	}
}

func TestMCPInitializeNegotiatesProtocol(t *testing.T) {
	server := newTestServer()
	handler := server.Handler()

	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`
	rec := mcpPost(t, handler, body, mcpTestToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("Mcp-Session-Id") == "" {
		t.Fatal("expected Mcp-Session-Id header on initialize")
	}

	payload := decodeMCPResponse(t, rec)
	result, ok := payload["result"].(map[string]any)
	if !ok {
		t.Fatalf("missing result: %v", payload)
	}
	if got := result["protocolVersion"]; got != "2025-03-26" {
		t.Fatalf("protocolVersion = %v, want 2025-03-26", got)
	}
	serverInfo, _ := result["serverInfo"].(map[string]any)
	if serverInfo["name"] != "resin" {
		t.Fatalf("serverInfo.name = %v, want resin", serverInfo["name"])
	}
	capabilities, _ := result["capabilities"].(map[string]any)
	if _, ok := capabilities["tools"]; !ok {
		t.Fatal("expected tools capability")
	}

	// Unknown protocol versions fall back to the newest supported revision.
	body = `{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`
	rec = mcpPost(t, handler, body, mcpTestToken)
	payload = decodeMCPResponse(t, rec)
	result, _ = payload["result"].(map[string]any)
	if got := result["protocolVersion"]; got != mcpProtocolVersion {
		t.Fatalf("fallback protocolVersion = %v, want %s", got, mcpProtocolVersion)
	}
}

func TestMCPToolsListExposesControlPlaneTools(t *testing.T) {
	server := newTestServer()
	handler := server.Handler()

	rec := mcpPost(t, handler, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, mcpTestToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	payload := decodeMCPResponse(t, rec)
	result, _ := payload["result"].(map[string]any)
	tools, _ := result["tools"].([]any)
	if len(tools) < 30 {
		t.Fatalf("tool count = %d, want >= 30", len(tools))
	}

	names := make(map[string]bool, len(tools))
	for _, raw := range tools {
		tool, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("unexpected tool entry: %v", raw)
		}
		name, _ := tool["name"].(string)
		names[name] = true

		schema, ok := tool["inputSchema"].(map[string]any)
		if !ok || schema["type"] != "object" {
			t.Fatalf("tool %s has invalid inputSchema: %v", name, tool["inputSchema"])
		}
		if _, ok := tool["annotations"].(map[string]any); !ok {
			t.Fatalf("tool %s missing annotations", name)
		}
	}

	for _, want := range []string{
		"resin_list_platforms",
		"resin_create_platform",
		"resin_list_subscriptions",
		"resin_refresh_subscription",
		"resin_list_nodes",
		"resin_delete_lease",
		"resin_list_endpoints",
		"resin_update_system_config",
		"resin_list_request_logs",
	} {
		if !names[want] {
			t.Fatalf("missing tool %s", want)
		}
	}
}

func TestMCPNotificationReturnsAccepted(t *testing.T) {
	server := newTestServer()
	rec := mcpPost(t, server.Handler(), `{"jsonrpc":"2.0","method":"notifications/initialized"}`, mcpTestToken)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("expected empty body, got %q", rec.Body.String())
	}
}

func TestMCPBatchRequest(t *testing.T) {
	server := newTestServer()
	body := `[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"}]`
	rec := mcpPost(t, server.Handler(), body, mcpTestToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	var responses []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &responses); err != nil {
		t.Fatalf("decode batch response: %v", err)
	}
	if len(responses) != 1 {
		t.Fatalf("response count = %d, want 1", len(responses))
	}
	if _, ok := responses[0]["result"].(map[string]any); !ok {
		t.Fatalf("unexpected batch response: %v", responses[0])
	}
}

func TestMCPUnknownMethodAndTool(t *testing.T) {
	server := newTestServer()
	handler := server.Handler()

	payload := decodeMCPResponse(t, mcpPost(t, handler, `{"jsonrpc":"2.0","id":1,"method":"bogus/method"}`, mcpTestToken))
	errObj, _ := payload["error"].(map[string]any)
	if errObj["code"] != float64(-32601) {
		t.Fatalf("error code = %v, want -32601", errObj["code"])
	}

	payload = decodeMCPResponse(t, mcpPost(t, handler, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"nope"}}`, mcpTestToken))
	errObj, _ = payload["error"].(map[string]any)
	if errObj["code"] != float64(-32602) {
		t.Fatalf("error code = %v, want -32602", errObj["code"])
	}
}

func TestMCPToolCallReportsControlPlaneUnavailable(t *testing.T) {
	server := newTestServer()
	payload := decodeMCPResponse(t, mcpPost(t, server.Handler(),
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"resin_list_platforms","arguments":{}}}`,
		mcpTestToken))

	result, _ := payload["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("isError = %v, want true", result["isError"])
	}
	content, _ := result["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("content length = %d, want 1", len(content))
	}
	text, _ := content[0].(map[string]any)
	if !strings.Contains(text["text"].(string), "control plane") {
		t.Fatalf("unexpected error text: %v", text["text"])
	}
}

func TestMCPMethodNotAllowed(t *testing.T) {
	server := newTestServer()
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+mcpTestToken)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestMCPInfoEndpoint(t *testing.T) {
	server := newTestServer()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/info", nil)
	req.Header.Set("Authorization", "Bearer "+mcpTestToken)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	var info mcpInfoResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode info: %v", err)
	}
	if !info.Enabled || info.Endpoint != mcpEndpointPath {
		t.Fatalf("unexpected info: %+v", info)
	}
	if !info.Auth.Required || info.Auth.Env != "RESIN_ADMIN_TOKEN" {
		t.Fatalf("unexpected auth info: %+v", info.Auth)
	}
	if len(info.Tools) < 30 {
		t.Fatalf("tool count = %d, want >= 30", len(info.Tools))
	}
	if info.Transport != "streamable-http" {
		t.Fatalf("transport = %s, want streamable-http", info.Transport)
	}
}

func TestMCPInfoEndpointRequiresAuth(t *testing.T) {
	server := newTestServer()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/info", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestMCPAuthDisabledWhenTokenEmpty(t *testing.T) {
	mcp := newMCPServer("", service.SystemInfo{}, nil, nil, nil, 0)
	req := httptest.NewRequest(http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mcp.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 when the admin token is empty", rec.Code)
	}
}
