package api

import "net/http"

// HandleMCPInfo returns a handler for GET /api/v1/mcp/info.
// It describes the MCP endpoint, its authentication scheme and the tool
// catalogue so the WebUI can render setup instructions.
func HandleMCPInfo(mcp *mcpServer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, mcp.info())
	}
}
