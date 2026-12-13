# Resin 可观测接入（Prometheus / Grafana）

Resin 在管理页面的同一端口上提供 `GET /metrics`，输出 Prometheus 文本格式（`text/plain; version=0.0.4`）。数据全部来自内存快照，不查询 `metrics.db`。

## 1. 启用与鉴权

| 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `RESIN_METRICS_ENABLED` | `true` | 设为 `false` 时 `/metrics` 返回 404 |
| `RESIN_METRICS_TOKEN` | 空 | 只读抓取令牌；为空时回退到 `RESIN_ADMIN_TOKEN` |

- 只要 `RESIN_METRICS_TOKEN` 或 `RESIN_ADMIN_TOKEN` 任一非空，就必须携带 `Authorization: Bearer <token>`。
- 两者都为空时 `/metrics` 不鉴权（与现有控制面语义一致）。
- `/metrics` 受接入点“管理页面”开关约束；关闭该能力的接入点返回 404。

快速验证：

```bash
curl -H "Authorization: Bearer $RESIN_METRICS_TOKEN" https://<resin-host>:2260/metrics
```

## 2. Prometheus 抓取配置

```yaml
scrape_configs:
  - job_name: resin
    scrape_interval: 15s
    scrape_timeout: 10s
    metrics_path: /metrics
    scheme: https
    authorization:
      type: Bearer
      credentials: "<RESIN_METRICS_TOKEN>"
    static_configs:
      - targets: ['resin.core.codeon.cn']
        labels: { instance: 'core', service: 'resin' }
```

- 使用只读令牌，不要分发管理员令牌。
- 配置文件包含明文令牌。Docker 部署的 Prometheus 通常以非 root 用户运行，`prometheus.yml` 必须保持容器可读；如需收紧权限，建议改用 `credentials_file` 指向单独挂载的只读文件。
- 开启 `--web.enable-lifecycle` 后可用 `curl -X POST http://127.0.0.1:9090/-/reload` 热加载。

## 3. Grafana 仪表盘

`resin-overview.json` 可直接导入 Grafana：

- 数据源 UID 为 `prometheus`；如你的数据源 UID 不同，导入后修改面板数据源即可。
- 使用文件式 provisioning 时，把 JSON 放到 Grafana 的 dashboards 目录即可自动加载。
- 面板：节点健康率、健康/总节点、活跃租约、TCP 连接、吞吐、请求速率与成功率、延迟 P50/P95/P99、探测速率、分平台请求速率与可路由节点数。

## 4. 指标说明

| 指标 | 类型 | 标签 | 说明 |
| --- | --- | --- | --- |
| `resin_build_info` | gauge | `version` `commit` `go_version` | 固定值 1 |
| `resin_uptime_seconds` | gauge | - | 进程运行时长 |
| `resin_go_goroutines` | gauge | - | goroutine 数 |
| `resin_go_memstats_heap_alloc_bytes` | gauge | - | 堆分配字节 |
| `resin_go_memstats_sys_bytes` | gauge | - | 向操作系统申请的内存 |
| `resin_proxy_ingress_bytes_total` | counter | - | 客户端入站字节 |
| `resin_proxy_egress_bytes_total` | counter | - | 客户端出站字节 |
| `resin_requests_total` | counter | - | 代理请求总数 |
| `resin_requests_success_total` | counter | - | 成功请求总数 |
| `resin_request_duration_seconds_bucket` / `_count` | histogram | `le` | 访问延迟（不含隧道 CONNECT） |
| `resin_probe_events_total` | counter | `kind` | 主动探测次数（egress / latency） |
| `resin_connections_inbound` | gauge | - | 当前入站 TCP 连接 |
| `resin_connections_outbound` | gauge | - | 当前出站 TCP 连接 |
| `resin_throughput_bytes_per_second` | gauge | `direction` | 实时吞吐 |
| `resin_nodes_total` | gauge | - | 全局节点总数 |
| `resin_nodes_healthy` | gauge | - | 健康且启用的节点数 |
| `resin_egress_ips_total` | gauge | - | 出口 IP 总数 |
| `resin_egress_ips_healthy` | gauge | - | 健康节点出口 IP 数 |
| `resin_leases_total` | gauge | - | 活跃租约总数 |
| `resin_platform_leases` | gauge | `platform` | 分平台租约数 |
| `resin_platform_requests_total` | counter | `platform` | 分平台请求数 |
| `resin_platform_requests_success_total` | counter | `platform` | 分平台成功请求数 |
| `resin_platform_request_duration_seconds_bucket` / `_count` | histogram | `platform` `le` | 分平台访问延迟 |
| `resin_platform_routable_nodes` | gauge | `platform` | 分平台可路由节点数 |
| `resin_platform_egress_ips` | gauge | `platform` | 分平台出口 IP 数 |

### 注意事项

- **不暴露节点级指标**：十万级节点会产生不可控的标签基数。
- **延迟直方图没有 `_sum`**：原始数据只有分桶计数，因此无法直接计算平均值；`histogram_quantile()` 不受影响。
- **计数器在重启后归零**：查询时使用 `rate()` / `increase()`。
- 平台重命名会产生新的时间序列，属于预期行为。
