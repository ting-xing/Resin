export type McpAuthInfo = {
  scheme: string;
  env: string;
  required: boolean;
};

export type McpToolInfo = {
  name: string;
  title: string;
  description: string;
  read_only: boolean;
};

export type McpInfo = {
  enabled: boolean;
  endpoint: string;
  transport: string;
  protocol_versions: string[];
  server_info: {
    name?: string;
    version?: string;
  };
  auth: McpAuthInfo;
  tools: McpToolInfo[];
};
