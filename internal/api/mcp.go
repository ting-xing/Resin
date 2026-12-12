package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/Resinat/Resin/internal/config"
	"github.com/Resinat/Resin/internal/requestlog"
	"github.com/Resinat/Resin/internal/service"
)

const (
	// mcpEndpointPath is the control-plane path that serves the MCP endpoint.
	mcpEndpointPath = "/mcp"
	// mcpProtocolVersion is the newest MCP revision supported by this server.
	mcpProtocolVersion = "2025-06-18"
	// mcpDefaultMaxBodyBytes caps JSON-RPC payloads when the API limit is unset.
	mcpDefaultMaxBodyBytes = 1 << 20
	// mcpToolCallTimeout bounds a single tools/call execution.
	mcpToolCallTimeout = 2 * time.Minute
)

var mcpSupportedProtocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

var errControlPlaneUnavailable = errors.New("control plane is not available")

// mcpServer implements the Model Context Protocol Streamable HTTP transport
// for the Resin control plane. Authentication reuses RESIN_ADMIN_TOKEN.
type mcpServer struct {
	adminToken     string
	systemInfo     service.SystemInfo
	runtimeCfg     *atomic.Pointer[config.RuntimeConfig]
	cp             *service.ControlPlaneService
	requestLogRepo *requestlog.Repo
	maxBodyBytes   int64
	tools          []mcpTool
	toolsByName    map[string]mcpTool
}

func newMCPServer(
	adminToken string,
	systemInfo service.SystemInfo,
	runtimeCfg *atomic.Pointer[config.RuntimeConfig],
	cp *service.ControlPlaneService,
	requestLogRepo *requestlog.Repo,
	apiMaxBodyBytes int64,
) *mcpServer {
	maxBodyBytes := apiMaxBodyBytes
	if maxBodyBytes <= 0 {
		maxBodyBytes = mcpDefaultMaxBodyBytes
	}
	s := &mcpServer{
		adminToken:     adminToken,
		systemInfo:     systemInfo,
		runtimeCfg:     runtimeCfg,
		cp:             cp,
		requestLogRepo: requestLogRepo,
		maxBodyBytes:   maxBodyBytes,
	}
	s.tools = s.buildTools()
	s.toolsByName = make(map[string]mcpTool, len(s.tools))
	for _, tool := range s.tools {
		s.toolsByName[tool.Name] = tool
	}
	return s
}

// ServeHTTP implements the Streamable HTTP transport. Only the JSON response
// mode is supported: clients must POST JSON-RPC messages. Server-to-client SSE
// streaming is intentionally not offered.
func (s *mcpServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.authorize(w, r) {
		return
	}

	switch r.Method {
	case http.MethodPost:
		s.handlePost(w, r)
	case http.MethodGet:
		w.Header().Set("Allow", "POST, DELETE")
		WriteError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED",
			"server-to-client SSE streams are not supported; POST JSON-RPC requests to this endpoint")
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "POST, DELETE")
		WriteError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	}
}

func (s *mcpServer) authorize(w http.ResponseWriter, r *http.Request) bool {
	// An empty configured admin token means authentication is intentionally disabled,
	// matching the control-plane API behavior.
	if s.adminToken == "" {
		return true
	}

	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="resin-mcp"`)
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "missing Authorization header")
		return false
	}

	const prefix = "Bearer "
	if len(header) < len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="resin-mcp"`)
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "invalid Authorization header format")
		return false
	}

	token := strings.TrimSpace(header[len(prefix):])
	if subtle.ConstantTimeCompare([]byte(token), []byte(s.adminToken)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="resin-mcp"`)
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "invalid admin token")
		return false
	}
	return true
}

func (s *mcpServer) handlePost(w http.ResponseWriter, r *http.Request) {
	if contentType := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))); contentType != "" &&
		!strings.HasPrefix(contentType, "application/json") {
		WriteError(w, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE",
			"Content-Type must be application/json")
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.maxBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			WriteError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE",
				"request body too large")
			return
		}
		WriteError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "failed to read request body")
		return
	}

	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		writeMCPJSONRPC(w, http.StatusBadRequest, mcpErrorResponse(nil, -32700, "parse error: empty body"))
		return
	}

	var messages []json.RawMessage
	isBatch := false
	if trimmed[0] == '[' {
		isBatch = true
		if err := json.Unmarshal(trimmed, &messages); err != nil {
			writeMCPJSONRPC(w, http.StatusBadRequest, mcpErrorResponse(nil, -32700, "parse error"))
			return
		}
		if len(messages) == 0 {
			writeMCPJSONRPC(w, http.StatusBadRequest, mcpErrorResponse(nil, -32600, "invalid request: empty batch"))
			return
		}
	} else {
		messages = []json.RawMessage{trimmed}
	}

	responses := make([]mcpResponse, 0, len(messages))
	sessionID := ""
	for _, raw := range messages {
		resp, hasResponse, newSession := s.handleMessage(r.Context(), raw)
		if newSession != "" {
			sessionID = newSession
		}
		if hasResponse {
			responses = append(responses, resp)
		}
	}

	if sessionID != "" {
		w.Header().Set("Mcp-Session-Id", sessionID)
	}

	if len(responses) == 0 {
		// Notifications and responses only: nothing to return.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if isBatch {
		writeMCPJSONRPC(w, http.StatusOK, responses)
		return
	}
	writeMCPJSONRPC(w, http.StatusOK, responses[0])
}

type mcpMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

func writeMCPJSONRPC(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func mcpErrorResponse(id json.RawMessage, code int, message string) mcpResponse {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return mcpResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &mcpError{Code: code, Message: message},
	}
}

func mcpResultResponse(id json.RawMessage, result any) mcpResponse {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return mcpResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func (s *mcpServer) handleMessage(ctx context.Context, raw json.RawMessage) (mcpResponse, bool, string) {
	var msg mcpMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return mcpErrorResponse(nil, -32700, "parse error"), true, ""
	}

	if msg.JSONRPC != "" && msg.JSONRPC != "2.0" {
		return mcpErrorResponse(msg.ID, -32600, `invalid request: jsonrpc must be "2.0"`), true, ""
	}

	// Messages without an id are notifications; they never get a response.
	if len(msg.ID) == 0 {
		return mcpResponse{}, false, ""
	}

	if msg.Method == "" {
		return mcpErrorResponse(msg.ID, -32600, "invalid request: method is required"), true, ""
	}

	switch msg.Method {
	case "initialize":
		return mcpResultResponse(msg.ID, s.initializeResult(msg.Params)), true, uuid.NewString()
	case "ping":
		return mcpResultResponse(msg.ID, map[string]any{}), true, ""
	case "tools/list":
		return mcpResultResponse(msg.ID, s.toolsListResult()), true, ""
	case "tools/call":
		return s.handleToolCall(ctx, msg), true, ""
	default:
		return mcpErrorResponse(msg.ID, -32601, fmt.Sprintf("method not found: %s", msg.Method)), true, ""
	}
}

func (s *mcpServer) initializeResult(params json.RawMessage) map[string]any {
	var request struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &request)

	version := mcpProtocolVersion
	if slices.Contains(mcpSupportedProtocolVersions, request.ProtocolVersion) {
		version = request.ProtocolVersion
	}

	name := s.systemInfo.Version
	if name == "" {
		name = "dev"
	}

	return map[string]any{
		"protocolVersion": version,
		"capabilities": map[string]any{
			"tools": map[string]any{"listChanged": false},
		},
		"serverInfo": map[string]any{
			"name":    "resin",
			"title":   "Resin Control Plane",
			"version": name,
		},
		"instructions": "Resin proxy-pool control plane. All tools operate on the same state as the " +
			"administrative WebUI and REST API. Destructive tools (create/update/delete) take effect immediately.",
	}
}

func (s *mcpServer) toolsListResult() map[string]any {
	tools := make([]map[string]any, 0, len(s.tools))
	for _, tool := range s.tools {
		tools = append(tools, map[string]any{
			"name":        tool.Name,
			"title":       tool.Title,
			"description": tool.Description,
			"inputSchema": tool.InputSchema,
			"annotations": map[string]any{
				"readOnlyHint": tool.ReadOnly,
			},
		})
	}
	return map[string]any{"tools": tools}
}

func (s *mcpServer) handleToolCall(ctx context.Context, msg mcpMessage) mcpResponse {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(msg.Params, &params); err != nil {
		return mcpErrorResponse(msg.ID, -32602, "invalid params: "+err.Error())
	}
	if strings.TrimSpace(params.Name) == "" {
		return mcpErrorResponse(msg.ID, -32602, "invalid params: tool name is required")
	}

	tool, ok := s.toolsByName[params.Name]
	if !ok {
		return mcpErrorResponse(msg.ID, -32602, "unknown tool: "+params.Name)
	}

	args := params.Arguments
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage("{}")
	}

	callCtx, cancel := context.WithTimeout(ctx, mcpToolCallTimeout)
	defer cancel()

	value, err := runMCPTool(callCtx, tool, args)
	if err != nil {
		return mcpResultResponse(msg.ID, mcpToolErrorResult(err))
	}
	return mcpResultResponse(msg.ID, mcpToolSuccessResult(value))
}

func runMCPTool(ctx context.Context, tool mcpTool, args json.RawMessage) (value any, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("tool %s panicked: %v", tool.Name, recovered)
		}
	}()
	if tool.Handler == nil {
		return nil, fmt.Errorf("tool %s has no handler", tool.Name)
	}
	return tool.Handler(ctx, args)
}

func mcpToolSuccessResult(value any) map[string]any {
	text, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return mcpToolErrorResult(fmt.Errorf("encode result: %w", err))
	}
	return map[string]any{
		"content": []any{
			map[string]any{"type": "text", "text": string(text)},
		},
		"isError": false,
	}
}

func mcpToolErrorResult(err error) map[string]any {
	message := "tool execution failed"
	if err != nil {
		message = err.Error()
	}
	return map[string]any{
		"content": []any{
			map[string]any{"type": "text", "text": message},
		},
		"isError": true,
	}
}
