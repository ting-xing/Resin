import { apiRequest } from "../../lib/api-client";
import type { McpInfo } from "./types";

export async function getMcpInfo(): Promise<McpInfo> {
  return apiRequest<McpInfo>("/api/v1/mcp/info");
}
