import { useQuery } from "@tanstack/react-query";
import { AlertTriangle, Bot, Check, Copy, Search } from "lucide-react";
import { useMemo, useState } from "react";
import { Badge } from "../../components/ui/Badge";
import { Button } from "../../components/ui/Button";
import { Card } from "../../components/ui/Card";
import { Input } from "../../components/ui/Input";
import { ToastContainer } from "../../components/ui/Toast";
import { useToast } from "../../hooks/useToast";
import { useI18n } from "../../i18n";
import { formatApiErrorMessage } from "../../lib/error-message";
import { getMcpInfo } from "./api";
import type { McpToolInfo } from "./types";

const EMPTY_TOOLS: McpToolInfo[] = [];
const TOKEN_PLACEHOLDER = "$RESIN_ADMIN_TOKEN";

function buildClientConfig(endpoint: string) {
  return JSON.stringify(
    {
      mcpServers: {
        resin: {
          type: "http",
          url: endpoint,
          headers: {
            Authorization: `Bearer ${TOKEN_PLACEHOLDER}`,
          },
        },
      },
    },
    null,
    2,
  );
}

function buildCurlExample(endpoint: string) {
  return [
    `curl -s ${endpoint} \\`,
    `  -H "Authorization: Bearer ${TOKEN_PLACEHOLDER}" \\`,
    `  -H "Content-Type: application/json" \\`,
    `  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'`,
  ].join("\n");
}

export function McpPage() {
  const { t } = useI18n();
  const [search, setSearch] = useState("");
  const [copiedKey, setCopiedKey] = useState("");
  const { toasts, showToast, dismissToast } = useToast();

  const infoQuery = useQuery({
    queryKey: ["mcp-info"],
    queryFn: getMcpInfo,
    staleTime: 60_000,
  });

  const info = infoQuery.data;
  const endpoint = info ? `${window.location.origin}${info.endpoint}` : `${window.location.origin}/mcp`;
  const clientConfig = useMemo(() => buildClientConfig(endpoint), [endpoint]);
  const curlExample = useMemo(() => buildCurlExample(endpoint), [endpoint]);

  const tools = info?.tools ?? EMPTY_TOOLS;
  const readOnlyCount = tools.filter((tool) => tool.read_only).length;
  const keyword = search.trim().toLowerCase();
  const filteredTools = useMemo(() => {
    if (!keyword) {
      return tools;
    }
    return tools.filter(
      (tool) =>
        tool.name.toLowerCase().includes(keyword) ||
        tool.title.toLowerCase().includes(keyword) ||
        tool.description.toLowerCase().includes(keyword),
    );
  }, [tools, keyword]);

  const copy = async (key: string, text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedKey(key);
      window.setTimeout(() => setCopiedKey((current) => (current === key ? "" : current)), 1_500);
      showToast("success", t("已复制到剪贴板"));
    } catch {
      showToast("error", t("复制失败，请手动选择文本"));
    }
  };

  return (
    <section className="mcp-page">
      <header className="module-header">
        <div>
          <p className="eyebrow">{t("AI 接入")}</p>
          <h2 className="page-title">{t("MCP 服务")}</h2>
          <p className="muted">{t("通过 Model Context Protocol 将 Resin 控制面能力开放给 AI 客户端。")}</p>
        </div>
        <Badge variant={info?.enabled === false ? "warning" : "success"}>
          {info?.enabled === false ? t("未启用") : t("已启用")}
        </Badge>
      </header>

      <ToastContainer toasts={toasts} onDismiss={dismissToast} />

      {infoQuery.isError ? (
        <div className="callout callout-warning mcp-error" role="alert">
          <AlertTriangle size={16} />
          <span>{formatApiErrorMessage(infoQuery.error, t)}</span>
        </div>
      ) : null}

      <div className="mcp-summary-grid">
        <Card className="mcp-card">
          <div className="mcp-card-head">
            <Bot size={18} />
            <h3>{t("连接信息")}</h3>
          </div>
          <div className="mcp-kv">
            <div className="mcp-kv-row">
              <span className="mcp-kv-label">{t("服务端点")}</span>
              <code className="mcp-code-inline">{endpoint}</code>
              <Button
                variant="ghost"
                size="sm"
                onClick={() => copy("endpoint", endpoint)}
                aria-label={t("复制")}
              >
                {copiedKey === "endpoint" ? <Check size={14} /> : <Copy size={14} />}
              </Button>
            </div>
            <div className="mcp-kv-row">
              <span className="mcp-kv-label">{t("传输方式")}</span>
              <span>{info?.transport ?? "streamable-http"}</span>
            </div>
            <div className="mcp-kv-row">
              <span className="mcp-kv-label">{t("协议版本")}</span>
              <span>{info?.protocol_versions?.join(" / ") ?? "-"}</span>
            </div>
            <div className="mcp-kv-row">
              <span className="mcp-kv-label">{t("认证方式")}</span>
              <span>
                {t("Bearer 令牌，取自")} <code className="mcp-code-inline">RESIN_ADMIN_TOKEN</code>
                {info && !info.auth.required ? ` ${t("（当前未启用认证）")}` : ""}
              </span>
            </div>
          </div>
        </Card>

        <Card className="mcp-card">
          <div className="mcp-card-head">
            <h3>{t("工具概览")}</h3>
          </div>
          <div className="mcp-stat-grid">
            <div className="mcp-stat">
              <span className="mcp-stat-value">{info ? tools.length : "-"}</span>
              <span className="mcp-stat-label">{t("工具数量")}</span>
            </div>
            <div className="mcp-stat">
              <span className="mcp-stat-value">{info ? readOnlyCount : "-"}</span>
              <span className="mcp-stat-label">{t("只读工具")}</span>
            </div>
            <div className="mcp-stat">
              <span className="mcp-stat-value">{info ? tools.length - readOnlyCount : "-"}</span>
              <span className="mcp-stat-label">{t("写入工具")}</span>
            </div>
          </div>
          <p className="mcp-hint">{t("工具与服务端控制面 API 操作同一份状态，写入类工具立即生效。")}</p>
        </Card>
      </div>

      <Card className="mcp-card">
        <div className="mcp-card-head">
          <h3>{t("客户端配置")}</h3>
        </div>
        <p className="mcp-hint">{t("在支持 Streamable HTTP 的 AI 客户端中加入以下配置即可连接。")}</p>
        <div className="mcp-code-block">
          <pre className="mcp-code">{clientConfig}</pre>
          <Button variant="secondary" size="sm" onClick={() => copy("config", clientConfig)}>
            {copiedKey === "config" ? t("已复制") : t("复制配置")}
          </Button>
        </div>

        <p className="mcp-hint" style={{ marginTop: 18 }}>{t("也可以用 curl 快速验证工具列表。")}</p>
        <div className="mcp-code-block">
          <pre className="mcp-code">{curlExample}</pre>
          <Button variant="secondary" size="sm" onClick={() => copy("curl", curlExample)}>
            {copiedKey === "curl" ? t("已复制") : t("复制命令")}
          </Button>
        </div>
      </Card>

      <Card className="mcp-card">
        <div className="mcp-toolbar">
          <div className="mcp-card-head">
            <h3>{t("工具列表")}</h3>
            {info ? <span className="muted mcp-tool-count">{t("共 {{count}} 个", { count: tools.length })}</span> : null}
          </div>
          <div className="mcp-search">
            <Search size={15} />
            <Input
              value={search}
              onChange={(event) => setSearch(event.target.value)}
              placeholder={t("搜索工具名称或说明")}
              aria-label={t("搜索工具")}
            />
          </div>
        </div>

        {infoQuery.isLoading ? (
          <p className="muted">{t("正在加载 MCP 信息...")}</p>
        ) : filteredTools.length === 0 ? (
          <p className="muted">{t("没有匹配的工具")}</p>
        ) : (
          <div className="data-table-wrap">
            <table className="data-table mcp-tools-table">
              <thead>
                <tr>
                  <th>{t("工具")}</th>
                  <th>{t("说明")}</th>
                  <th>{t("类型")}</th>
                </tr>
              </thead>
              <tbody>
                {filteredTools.map((tool) => (
                  <tr key={tool.name}>
                    <td>
                      <code className="mcp-tool-name">{tool.name}</code>
                    </td>
                    <td>
                      <div className="mcp-tool-desc">{tool.description}</div>
                      <div className="mcp-tool-title">{tool.title}</div>
                    </td>
                    <td>
                      <Badge variant={tool.read_only ? "info" : "warning"}>
                        {tool.read_only ? t("只读") : t("写入")}
                      </Badge>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
    </section>
  );
}
