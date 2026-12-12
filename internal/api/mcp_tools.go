package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Resinat/Resin/internal/config"
	"github.com/Resinat/Resin/internal/requestlog"
	"github.com/Resinat/Resin/internal/service"
)

// mcpTool describes a single MCP tool exposed by the control plane.
type mcpTool struct {
	Name        string
	Title       string
	Description string
	InputSchema map[string]any
	ReadOnly    bool
	Handler     func(ctx context.Context, args json.RawMessage) (any, error)
}

const (
	mcpDefaultListLimit = 50
	mcpMaxListLimit     = 1000
)

// --- schema helpers ---

func mcpSchema(properties map[string]any, required ...string) map[string]any {
	schema := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func mcpString(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func mcpStringEnum(description string, values ...string) map[string]any {
	return map[string]any{
		"type":        "string",
		"description": description,
		"enum":        values,
	}
}

func mcpBool(description string) map[string]any {
	return map[string]any{"type": "boolean", "description": description}
}

func mcpInteger(description string) map[string]any {
	return map[string]any{"type": "integer", "description": description}
}

func mcpStringArray(description string) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": description,
		"items":       map[string]any{"type": "string"},
	}
}

func mcpObject(description string) map[string]any {
	return map[string]any{"type": "object", "description": description}
}

// --- argument helpers ---

type mcpIDArgs struct {
	ID string `json:"id"`
}

type mcpPatchArgs struct {
	ID    string          `json:"id"`
	Patch json.RawMessage `json:"patch"`
}

func decodeMCPArguments(raw json.RawMessage, target any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if err := json.Unmarshal(trimmed, target); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func requireMCPID(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("id is required")
	}
	return nil
}

func mcpPatch(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, fmt.Errorf("patch is required")
	}
	var probe map[string]any
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return nil, fmt.Errorf("patch must be a JSON object")
	}
	return trimmed, nil
}

func parseMCPTimestamp(value string) (int64, error) {
	ts, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return 0, fmt.Errorf("must be an RFC3339 timestamp")
	}
	return ts.UnixNano(), nil
}

func clampMCPLimit(limit, fallback, max int) int {
	if limit <= 0 {
		limit = fallback
	}
	if limit > max {
		limit = max
	}
	return limit
}

func (s *mcpServer) controlPlane() (*service.ControlPlaneService, error) {
	if s.cp == nil {
		return nil, errControlPlaneUnavailable
	}
	return s.cp, nil
}

func (s *mcpServer) currentRuntimeConfig() *config.RuntimeConfig {
	if s.runtimeCfg != nil {
		if cfg := s.runtimeCfg.Load(); cfg != nil {
			return cfg
		}
	}
	return config.NewDefaultRuntimeConfig()
}

// buildTools assembles the MCP tool catalogue.
func (s *mcpServer) buildTools() []mcpTool {
	return []mcpTool{
		// --- System ---
		{
			Name:        "resin_get_system_info",
			Title:       "Get system info",
			Description: "Return Resin version, git commit, build time and process start time.",
			InputSchema: mcpSchema(map[string]any{}),
			ReadOnly:    true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				return s.systemInfo, nil
			},
		},
		{
			Name:        "resin_get_system_config",
			Title:       "Get runtime configuration",
			Description: "Return the hot-reloadable runtime configuration (routing, probing, logging, metrics).",
			InputSchema: mcpSchema(map[string]any{}),
			ReadOnly:    true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				return s.currentRuntimeConfig(), nil
			},
		},
		{
			Name:        "resin_update_system_config",
			Title:       "Update runtime configuration",
			Description: "Patch the runtime configuration. Only fields present in the patch object are updated; changes apply without a restart.",
			InputSchema: mcpSchema(map[string]any{
				"patch": mcpObject("Partial runtime configuration object."),
			}, "patch"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					Patch json.RawMessage `json:"patch"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				patch, err := mcpPatch(in.Patch)
				if err != nil {
					return nil, err
				}
				return cp.PatchRuntimeConfig(patch)
			},
		},

		// --- Platforms ---
		{
			Name:        "resin_list_platforms",
			Title:       "List platforms",
			Description: "List all platforms with their filters, sticky TTL, allocation policy and routable node counts.",
			InputSchema: mcpSchema(map[string]any{}),
			ReadOnly:    true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				return cp.ListPlatforms()
			},
		},
		{
			Name:        "resin_get_platform",
			Title:       "Get platform",
			Description: "Return a single platform by ID.",
			InputSchema: mcpSchema(map[string]any{
				"id": mcpString("Platform ID (UUID)."),
			}, "id"),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpIDArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				return cp.GetPlatform(in.ID)
			},
		},
		{
			Name:        "resin_preview_platform_filter",
			Title:       "Preview platform filter",
			Description: "Evaluate regex/region filters against the global node pool without creating a platform.",
			InputSchema: mcpSchema(map[string]any{
				"regex_filters":  mcpStringArray("Tag filter rules (OR by default; '*' prefix requires a match, '!' prefix excludes)."),
				"region_filters": mcpStringArray("Lowercase ISO region codes (e.g. us, hk). Empty means no region filtering."),
				"limit":          mcpInteger("Maximum number of matching nodes to return (default 50, max 1000)."),
			}),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					RegexFilters  []string `json:"regex_filters"`
					RegionFilters []string `json:"region_filters"`
					Limit         int      `json:"limit"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				limit := clampMCPLimit(in.Limit, mcpDefaultListLimit, mcpMaxListLimit)
				nodes, err := cp.PreviewFilter(service.PreviewFilterRequest{
					PlatformSpec: &service.PlatformSpecFilter{
						RegexFilters:  in.RegexFilters,
						RegionFilters: in.RegionFilters,
					},
				})
				if err != nil {
					return nil, err
				}
				total := len(nodes)
				if len(nodes) > limit {
					nodes = nodes[:limit]
				}
				return map[string]any{"items": nodes, "total": total, "limit": limit}, nil
			},
		},
		{
			Name:        "resin_create_platform",
			Title:       "Create platform",
			Description: "Create a new platform. Node tag rules match '<subscription>/<tag>'; '*' prefix requires a match and '!' prefix excludes.",
			InputSchema: mcpSchema(map[string]any{
				"name":                                 mcpString("Unique platform name (required)."),
				"sticky_ttl":                           mcpString("Lease lifetime as a Go duration, e.g. \"168h\"."),
				"regex_filters":                        mcpStringArray("Node tag filter rules."),
				"region_filters":                       mcpStringArray("Lowercase ISO region codes."),
				"reverse_proxy_miss_action":            mcpStringEnum("Behavior when account extraction fails.", "TREAT_AS_EMPTY", "REJECT"),
				"reverse_proxy_empty_account_behavior": mcpStringEnum("Behavior when the reverse-proxy account is empty.", "RANDOM", "FIXED_HEADER", "ACCOUNT_HEADER_RULE"),
				"reverse_proxy_fixed_account_header":   mcpString("Header name used when the empty-account behavior is FIXED_HEADER."),
				"allocation_policy":                    mcpStringEnum("Node allocation strategy for new leases.", "BALANCED", "PREFER_LOW_LATENCY", "PREFER_IDLE_IP"),
				"passive_circuit_breaker_disabled":     mcpBool("Disable passive circuit breaking for this platform."),
			}, "name"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var req service.CreatePlatformRequest
				if err := decodeMCPArguments(args, &req); err != nil {
					return nil, err
				}
				return cp.CreatePlatform(req)
			},
		},
		{
			Name:        "resin_update_platform",
			Title:       "Update platform",
			Description: "Patch an existing platform. Only fields present in the patch object are updated.",
			InputSchema: mcpSchema(map[string]any{
				"id":    mcpString("Platform ID (UUID)."),
				"patch": mcpObject("Partial platform object."),
			}, "id", "patch"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpPatchArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				patch, err := mcpPatch(in.Patch)
				if err != nil {
					return nil, err
				}
				return cp.UpdatePlatform(in.ID, patch)
			},
		},
		{
			Name:        "resin_delete_platform",
			Title:       "Delete platform",
			Description: "Delete a platform. The built-in Default platform cannot be deleted.",
			InputSchema: mcpSchema(map[string]any{
				"id": mcpString("Platform ID (UUID)."),
			}, "id"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpIDArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				if err := cp.DeletePlatform(in.ID); err != nil {
					return nil, err
				}
				return map[string]any{"status": "deleted", "id": in.ID}, nil
			},
		},
		{
			Name:        "resin_reset_platform",
			Title:       "Reset platform to default",
			Description: "Reset a platform configuration back to environment defaults, keeping its ID.",
			InputSchema: mcpSchema(map[string]any{
				"id": mcpString("Platform ID (UUID)."),
			}, "id"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpIDArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				return cp.ResetPlatformToDefault(in.ID)
			},
		},
		{
			Name:        "resin_rebuild_platform_view",
			Title:       "Rebuild platform routable view",
			Description: "Recompute the routable node view of a platform from current node state and filters.",
			InputSchema: mcpSchema(map[string]any{
				"id": mcpString("Platform ID (UUID)."),
			}, "id"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpIDArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				if err := cp.RebuildPlatformView(in.ID); err != nil {
					return nil, err
				}
				return map[string]any{"status": "ok", "id": in.ID}, nil
			},
		},

		// --- Subscriptions ---
		{
			Name:        "resin_list_subscriptions",
			Title:       "List subscriptions",
			Description: "List subscriptions with source, interval, enabled state, chain roles and node counts.",
			InputSchema: mcpSchema(map[string]any{
				"enabled": mcpBool("Filter by enabled state."),
			}),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					Enabled *bool `json:"enabled"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				return cp.ListSubscriptions(in.Enabled)
			},
		},
		{
			Name:        "resin_get_subscription",
			Title:       "Get subscription",
			Description: "Return a single subscription by ID.",
			InputSchema: mcpSchema(map[string]any{
				"id": mcpString("Subscription ID (UUID)."),
			}, "id"),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpIDArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				return cp.GetSubscription(in.ID)
			},
		},
		{
			Name:        "resin_create_subscription",
			Title:       "Create subscription",
			Description: "Create a remote (URL) or local (inline content) node subscription. Remote is the default source type.",
			InputSchema: mcpSchema(map[string]any{
				"name":                       mcpString("Unique subscription name (required)."),
				"source_type":                mcpStringEnum("Subscription source type.", "remote", "local"),
				"url":                        mcpString("Remote subscription URL (required for remote)."),
				"content":                    mcpString("Inline subscription content (required for local)."),
				"update_interval":            mcpString("Refresh interval as a Go duration (minimum 30s)."),
				"enabled":                    mcpBool("Whether the subscription is enabled."),
				"default_routing_disabled":   mcpBool("Exclude this subscription's nodes from the Default platform."),
				"ephemeral":                  mcpBool("Mark nodes from this subscription as ephemeral."),
				"incremental_alive_nodes":    mcpBool("Keep alive nodes when an incremental refresh omits them."),
				"chain_proxy":                mcpBool("Use this subscription's nodes as chain exits (landing nodes)."),
				"chain_relay":                mcpBool("Use this subscription's nodes as chain relays (jump hosts)."),
				"ephemeral_node_evict_delay": mcpString("Grace period before ephemeral nodes are evicted, e.g. \"72h\"."),
			}, "name"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var req service.CreateSubscriptionRequest
				if err := decodeMCPArguments(args, &req); err != nil {
					return nil, err
				}
				return cp.CreateSubscription(req)
			},
		},
		{
			Name:        "resin_update_subscription",
			Title:       "Update subscription",
			Description: "Patch an existing subscription. Only fields present in the patch object are updated.",
			InputSchema: mcpSchema(map[string]any{
				"id":    mcpString("Subscription ID (UUID)."),
				"patch": mcpObject("Partial subscription object."),
			}, "id", "patch"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpPatchArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				patch, err := mcpPatch(in.Patch)
				if err != nil {
					return nil, err
				}
				return cp.UpdateSubscription(in.ID, patch)
			},
		},
		{
			Name:        "resin_delete_subscription",
			Title:       "Delete subscription",
			Description: "Delete a subscription and detach its nodes from the pool.",
			InputSchema: mcpSchema(map[string]any{
				"id": mcpString("Subscription ID (UUID)."),
			}, "id"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpIDArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				if err := cp.DeleteSubscription(in.ID); err != nil {
					return nil, err
				}
				return map[string]any{"status": "deleted", "id": in.ID}, nil
			},
		},
		{
			Name:        "resin_refresh_subscription",
			Title:       "Refresh subscription",
			Description: "Trigger an immediate refresh and re-parse of a subscription.",
			InputSchema: mcpSchema(map[string]any{
				"id": mcpString("Subscription ID (UUID)."),
			}, "id"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpIDArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				if err := cp.RefreshSubscription(in.ID); err != nil {
					return nil, err
				}
				return map[string]any{"status": "refreshing", "id": in.ID}, nil
			},
		},
		{
			Name:        "resin_cleanup_subscription_circuit_open_nodes",
			Title:       "Clean up circuit-open nodes",
			Description: "Remove nodes of a subscription that stayed circuit-open, and report how many were removed.",
			InputSchema: mcpSchema(map[string]any{
				"id": mcpString("Subscription ID (UUID)."),
			}, "id"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpIDArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				removed, err := cp.CleanupSubscriptionCircuitOpenNodes(in.ID)
				if err != nil {
					return nil, err
				}
				return map[string]any{"removed": removed}, nil
			},
		},

		// --- Nodes ---
		{
			Name:        "resin_list_nodes",
			Title:       "List nodes",
			Description: "List nodes from the global pool with optional filters. Results are paginated.",
			InputSchema: mcpSchema(map[string]any{
				"platform_id":     mcpString("Only nodes routable inside this platform."),
				"subscription_id": mcpString("Only nodes owned by this subscription."),
				"enabled":         mcpBool("Filter by node enabled state."),
				"region":          mcpString("Filter by egress region code, e.g. us."),
				"circuit_open":    mcpBool("Filter by circuit-breaker state."),
				"has_outbound":    mcpBool("Filter by outbound readiness."),
				"egress_ip":       mcpString("Filter by egress IP."),
				"tag_keyword":     mcpString("Case-insensitive tag keyword."),
				"limit":           mcpInteger("Page size (default 50, max 1000)."),
				"offset":          mcpInteger("Page offset (default 0)."),
			}),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					PlatformID     *string `json:"platform_id"`
					SubscriptionID *string `json:"subscription_id"`
					Enabled        *bool   `json:"enabled"`
					Region         *string `json:"region"`
					CircuitOpen    *bool   `json:"circuit_open"`
					HasOutbound    *bool   `json:"has_outbound"`
					EgressIP       *string `json:"egress_ip"`
					TagKeyword     *string `json:"tag_keyword"`
					Limit          int     `json:"limit"`
					Offset         int     `json:"offset"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				limit := clampMCPLimit(in.Limit, mcpDefaultListLimit, mcpMaxListLimit)
				if in.Offset < 0 {
					in.Offset = 0
				}
				nodes, err := cp.ListNodes(service.NodeFilters{
					PlatformID:     in.PlatformID,
					SubscriptionID: in.SubscriptionID,
					Enabled:        in.Enabled,
					Region:         in.Region,
					CircuitOpen:    in.CircuitOpen,
					HasOutbound:    in.HasOutbound,
					EgressIP:       in.EgressIP,
					TagKeyword:     in.TagKeyword,
				})
				if err != nil {
					return nil, err
				}
				total := len(nodes)
				page := []service.NodeSummary{}
				if in.Offset < total {
					end := in.Offset + limit
					if end > total {
						end = total
					}
					page = nodes[in.Offset:end]
				}
				return map[string]any{
					"items":  page,
					"total":  total,
					"limit":  limit,
					"offset": in.Offset,
				}, nil
			},
		},
		{
			Name:        "resin_get_node",
			Title:       "Get node",
			Description: "Return a single node by hash, including health, egress IP, latency and chain state.",
			InputSchema: mcpSchema(map[string]any{
				"hash": mcpString("Node hash (hex)."),
			}, "hash"),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					Hash string `json:"hash"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if strings.TrimSpace(in.Hash) == "" {
					return nil, fmt.Errorf("hash is required")
				}
				return cp.GetNode(in.Hash)
			},
		},
		{
			Name:        "resin_probe_egress",
			Title:       "Probe node egress",
			Description: "Run an on-demand egress IP probe for a node and update its cached region.",
			InputSchema: mcpSchema(map[string]any{
				"hash": mcpString("Node hash (hex)."),
			}, "hash"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					Hash string `json:"hash"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if strings.TrimSpace(in.Hash) == "" {
					return nil, fmt.Errorf("hash is required")
				}
				return cp.ProbeEgress(in.Hash)
			},
		},
		{
			Name:        "resin_probe_latency",
			Title:       "Probe node latency",
			Description: "Run an on-demand latency probe for a node against a target URL.",
			InputSchema: mcpSchema(map[string]any{
				"hash": mcpString("Node hash (hex)."),
			}, "hash"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					Hash string `json:"hash"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if strings.TrimSpace(in.Hash) == "" {
					return nil, fmt.Errorf("hash is required")
				}
				return cp.ProbeLatency(in.Hash)
			},
		},

		// --- Leases ---
		{
			Name:        "resin_list_leases",
			Title:       "List leases",
			Description: "List sticky leases of a platform (account to node/egress IP bindings).",
			InputSchema: mcpSchema(map[string]any{
				"platform_id": mcpString("Platform ID (UUID)."),
			}, "platform_id"),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					PlatformID string `json:"platform_id"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.PlatformID); err != nil {
					return nil, fmt.Errorf("platform_id is required")
				}
				return cp.ListLeases(in.PlatformID)
			},
		},
		{
			Name:        "resin_get_lease",
			Title:       "Get lease",
			Description: "Return the lease bound to a platform account.",
			InputSchema: mcpSchema(map[string]any{
				"platform_id": mcpString("Platform ID (UUID)."),
				"account":     mcpString("Business account identifier."),
			}, "platform_id", "account"),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					PlatformID string `json:"platform_id"`
					Account    string `json:"account"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.PlatformID); err != nil {
					return nil, fmt.Errorf("platform_id is required")
				}
				if strings.TrimSpace(in.Account) == "" {
					return nil, fmt.Errorf("account is required")
				}
				return cp.GetLease(in.PlatformID, in.Account)
			},
		},
		{
			Name:        "resin_delete_lease",
			Title:       "Delete lease",
			Description: "Release the lease of a platform account so the next request is routed afresh.",
			InputSchema: mcpSchema(map[string]any{
				"platform_id": mcpString("Platform ID (UUID)."),
				"account":     mcpString("Business account identifier."),
			}, "platform_id", "account"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					PlatformID string `json:"platform_id"`
					Account    string `json:"account"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.PlatformID); err != nil {
					return nil, fmt.Errorf("platform_id is required")
				}
				if strings.TrimSpace(in.Account) == "" {
					return nil, fmt.Errorf("account is required")
				}
				if err := cp.DeleteLease(in.PlatformID, in.Account); err != nil {
					return nil, err
				}
				return map[string]any{"status": "deleted"}, nil
			},
		},
		{
			Name:        "resin_delete_all_leases",
			Title:       "Delete all leases",
			Description: "Release every lease of a platform.",
			InputSchema: mcpSchema(map[string]any{
				"platform_id": mcpString("Platform ID (UUID)."),
			}, "platform_id"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					PlatformID string `json:"platform_id"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.PlatformID); err != nil {
					return nil, fmt.Errorf("platform_id is required")
				}
				if err := cp.DeleteAllLeases(in.PlatformID); err != nil {
					return nil, err
				}
				return map[string]any{"status": "deleted"}, nil
			},
		},
		{
			Name:        "resin_get_ip_load",
			Title:       "Get egress IP load",
			Description: "Return per-egress-IP lease counts for a platform.",
			InputSchema: mcpSchema(map[string]any{
				"platform_id": mcpString("Platform ID (UUID)."),
			}, "platform_id"),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					PlatformID string `json:"platform_id"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.PlatformID); err != nil {
					return nil, fmt.Errorf("platform_id is required")
				}
				return cp.GetIPLoad(in.PlatformID)
			},
		},

		// --- Endpoints ---
		{
			Name:        "resin_list_endpoints",
			Title:       "List endpoints",
			Description: "List listening endpoints with their capability flags, source and runtime status.",
			InputSchema: mcpSchema(map[string]any{}),
			ReadOnly:    true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				return cp.ListEndpoints()
			},
		},
		{
			Name:        "resin_get_endpoint",
			Title:       "Get endpoint",
			Description: "Return a single endpoint by ID.",
			InputSchema: mcpSchema(map[string]any{
				"id": mcpString("Endpoint ID."),
			}, "id"),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpIDArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				return cp.GetEndpoint(in.ID)
			},
		},
		{
			Name:        "resin_create_endpoint",
			Title:       "Create endpoint",
			Description: "Create a listening endpoint. Capability flags default to enabled.",
			InputSchema: mcpSchema(map[string]any{
				"port":                    mcpInteger("Listening port (required)."),
				"enabled":                 mcpBool("Whether the endpoint is enabled."),
				"allow_management":        mcpBool("Serve the admin API and WebUI on this port."),
				"allow_proxy":             mcpBool("Allow proxy traffic on this port."),
				"require_proxy_auth_info": mcpBool("Force clients to send proxy credentials even when the proxy token is empty."),
				"allow_http_forward":      mcpBool("Allow HTTP forward proxy."),
				"allow_http_reverse":      mcpBool("Allow HTTP reverse proxy."),
				"allow_socks5":            mcpBool("Allow SOCKS5 proxy."),
			}, "port"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var req service.CreateEndpointRequest
				if err := decodeMCPArguments(args, &req); err != nil {
					return nil, err
				}
				return cp.CreateEndpoint(req)
			},
		},
		{
			Name:        "resin_update_endpoint",
			Title:       "Update endpoint",
			Description: "Patch an endpoint. Only fields present in the patch object are updated.",
			InputSchema: mcpSchema(map[string]any{
				"id":    mcpString("Endpoint ID."),
				"patch": mcpObject("Partial endpoint object."),
			}, "id", "patch"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpPatchArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				patch, err := mcpPatch(in.Patch)
				if err != nil {
					return nil, err
				}
				return cp.UpdateEndpoint(in.ID, patch)
			},
		},
		{
			Name:        "resin_delete_endpoint",
			Title:       "Delete endpoint",
			Description: "Delete a custom endpoint and stop its listener. The default endpoint is read-only.",
			InputSchema: mcpSchema(map[string]any{
				"id": mcpString("Endpoint ID."),
			}, "id"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in mcpIDArgs
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if err := requireMCPID(in.ID); err != nil {
					return nil, err
				}
				if err := cp.DeleteEndpoint(in.ID); err != nil {
					return nil, err
				}
				return map[string]any{"status": "deleted", "id": in.ID}, nil
			},
		},

		// --- Account header rules ---
		{
			Name:        "resin_list_account_header_rules",
			Title:       "List account header rules",
			Description: "List global reverse-proxy account extraction rules (URL prefix to header list).",
			InputSchema: mcpSchema(map[string]any{}),
			ReadOnly:    true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				return cp.ListAccountHeaderRules()
			},
		},
		{
			Name:        "resin_upsert_account_header_rule",
			Title:       "Upsert account header rule",
			Description: "Create or replace the header list used to extract an account for a URL prefix. Use '*' as the fallback prefix.",
			InputSchema: mcpSchema(map[string]any{
				"prefix":  mcpString("URL prefix, e.g. api.example.com/v1 or *."),
				"headers": mcpStringArray("Ordered header names to probe for a non-empty account value."),
			}, "prefix", "headers"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					Prefix  string   `json:"prefix"`
					Headers []string `json:"headers"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if strings.TrimSpace(in.Prefix) == "" {
					return nil, fmt.Errorf("prefix is required")
				}
				if len(in.Headers) == 0 {
					return nil, fmt.Errorf("headers must not be empty")
				}
				rule, created, err := cp.UpsertAccountHeaderRule(in.Prefix, in.Headers)
				if err != nil {
					return nil, err
				}
				return map[string]any{"rule": rule, "created": created}, nil
			},
		},
		{
			Name:        "resin_delete_account_header_rule",
			Title:       "Delete account header rule",
			Description: "Delete the account extraction rule bound to a URL prefix.",
			InputSchema: mcpSchema(map[string]any{
				"prefix": mcpString("URL prefix to delete."),
			}, "prefix"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					Prefix string `json:"prefix"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if strings.TrimSpace(in.Prefix) == "" {
					return nil, fmt.Errorf("prefix is required")
				}
				if err := cp.DeleteAccountHeaderRule(in.Prefix); err != nil {
					return nil, err
				}
				return map[string]any{"status": "deleted", "prefix": in.Prefix}, nil
			},
		},
		{
			Name:        "resin_resolve_account_header_rule",
			Title:       "Resolve account header rule",
			Description: "Show which header rule and headers would be selected for a given URL.",
			InputSchema: mcpSchema(map[string]any{
				"url": mcpString("Target URL, e.g. https://api.example.com/v1/users."),
			}, "url"),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					URL string `json:"url"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if strings.TrimSpace(in.URL) == "" {
					return nil, fmt.Errorf("url is required")
				}
				return cp.ResolveAccountHeaderRule(in.URL)
			},
		},

		// --- GeoIP ---
		{
			Name:        "resin_geoip_status",
			Title:       "Get GeoIP status",
			Description: "Return the GeoIP database modification time and the next scheduled update.",
			InputSchema: mcpSchema(map[string]any{}),
			ReadOnly:    true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				return cp.GetGeoIPStatus(), nil
			},
		},
		{
			Name:        "resin_geoip_lookup",
			Title:       "Look up IP region",
			Description: "Resolve an IP address to its region code using the local GeoIP database.",
			InputSchema: mcpSchema(map[string]any{
				"ip": mcpString("IPv4 or IPv6 address."),
			}, "ip"),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				var in struct {
					IP string `json:"ip"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				if strings.TrimSpace(in.IP) == "" {
					return nil, fmt.Errorf("ip is required")
				}
				region, err := cp.LookupIP(in.IP)
				if err != nil {
					return nil, err
				}
				return map[string]any{"ip": in.IP, "region": region}, nil
			},
		},
		{
			Name:        "resin_update_geoip",
			Title:       "Update GeoIP database",
			Description: "Trigger an immediate GeoIP database update.",
			InputSchema: mcpSchema(map[string]any{}),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				cp, err := s.controlPlane()
				if err != nil {
					return nil, err
				}
				if err := cp.UpdateGeoIPNow(); err != nil {
					return nil, err
				}
				return map[string]any{"status": "ok"}, nil
			},
		},

		// --- Request logs ---
		{
			Name:        "resin_list_request_logs",
			Title:       "List request logs",
			Description: "Query structured proxy request logs, newest first, with optional filters.",
			InputSchema: mcpSchema(map[string]any{
				"platform_id":   mcpString("Filter by platform ID."),
				"platform_name": mcpString("Filter by platform name."),
				"account":       mcpString("Filter by account."),
				"target_host":   mcpString("Filter by target host."),
				"egress_ip":     mcpString("Filter by egress IP."),
				"net_ok":        mcpBool("Filter by network success."),
				"http_status":   mcpInteger("Filter by exact upstream HTTP status."),
				"from":          mcpString("Only logs at or after this RFC3339 timestamp."),
				"to":            mcpString("Only logs before this RFC3339 timestamp."),
				"limit":         mcpInteger("Page size (default 50, max 500)."),
			}),
			ReadOnly: true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				if s.requestLogRepo == nil {
					return nil, fmt.Errorf("request log storage is not available")
				}
				var in struct {
					PlatformID   string `json:"platform_id"`
					PlatformName string `json:"platform_name"`
					Account      string `json:"account"`
					TargetHost   string `json:"target_host"`
					EgressIP     string `json:"egress_ip"`
					NetOK        *bool  `json:"net_ok"`
					HTTPStatus   *int   `json:"http_status"`
					From         string `json:"from"`
					To           string `json:"to"`
					Limit        int    `json:"limit"`
				}
				if err := decodeMCPArguments(args, &in); err != nil {
					return nil, err
				}
				filter := requestlog.ListFilter{
					PlatformID:   in.PlatformID,
					PlatformName: in.PlatformName,
					Account:      in.Account,
					TargetHost:   in.TargetHost,
					EgressIP:     in.EgressIP,
					NetOK:        in.NetOK,
					HTTPStatus:   in.HTTPStatus,
					Limit:        clampMCPLimit(in.Limit, mcpDefaultListLimit, 500),
				}
				if in.From != "" {
					ts, err := parseMCPTimestamp(in.From)
					if err != nil {
						return nil, fmt.Errorf("from: %w", err)
					}
					filter.After = ts
				}
				if in.To != "" {
					ts, err := parseMCPTimestamp(in.To)
					if err != nil {
						return nil, fmt.Errorf("to: %w", err)
					}
					filter.Before = ts
				}
				items, hasMore, cursor, err := s.requestLogRepo.List(filter)
				if err != nil {
					return nil, err
				}
				return map[string]any{
					"items":    items,
					"has_more": hasMore,
					"cursor":   cursor,
				}, nil
			},
		},
	}
}

// mcpInfoTool is the tool summary surfaced to the WebUI.
type mcpInfoTool struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	ReadOnly    bool   `json:"read_only"`
}

type mcpAuthInfo struct {
	Scheme   string `json:"scheme"`
	Env      string `json:"env"`
	Required bool   `json:"required"`
}

type mcpInfoResponse struct {
	Enabled          bool          `json:"enabled"`
	Endpoint         string        `json:"endpoint"`
	Transport        string        `json:"transport"`
	ProtocolVersions []string      `json:"protocol_versions"`
	ServerInfo       any           `json:"server_info"`
	Auth             mcpAuthInfo   `json:"auth"`
	Tools            []mcpInfoTool `json:"tools"`
}

func (s *mcpServer) info() mcpInfoResponse {
	tools := make([]mcpInfoTool, 0, len(s.tools))
	for _, tool := range s.tools {
		tools = append(tools, mcpInfoTool{
			Name:        tool.Name,
			Title:       tool.Title,
			Description: tool.Description,
			ReadOnly:    tool.ReadOnly,
		})
	}
	return mcpInfoResponse{
		Enabled:          true,
		Endpoint:         mcpEndpointPath,
		Transport:        "streamable-http",
		ProtocolVersions: append([]string(nil), mcpSupportedProtocolVersions...),
		ServerInfo: map[string]any{
			"name":    "resin",
			"version": s.systemInfo.Version,
		},
		Auth: mcpAuthInfo{
			Scheme:   "bearer",
			Env:      "RESIN_ADMIN_TOKEN",
			Required: s.adminToken != "",
		},
		Tools: tools,
	}
}

// readOnlyToolNames returns the tools that never mutate server state.
func (s *mcpServer) readOnlyToolNames() []string {
	names := make([]string, 0, len(s.tools))
	for _, tool := range s.tools {
		if tool.ReadOnly {
			names = append(names, tool.Name)
		}
	}
	slices.Sort(names)
	return names
}
