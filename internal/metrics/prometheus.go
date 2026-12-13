package metrics

import (
	"bufio"
	"io"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PromInfo carries process metadata for the Prometheus exposition endpoint.
type PromInfo struct {
	Version   string
	Commit    string
	StartedAt time.Time
	Now       time.Time
}

// WritePrometheus writes a snapshot of the in-memory metrics in the Prometheus
// text exposition format (version 0.0.4).
//
// The exposition only reads atomic counters, ring buffers and node-pool stats;
// it never touches metrics.db and never blocks the proxy hot path.
func (m *Manager) WritePrometheus(w io.Writer, info PromInfo) error {
	p := &promWriter{w: bufio.NewWriter(w)}

	now := info.Now
	if now.IsZero() {
		now = time.Now()
	}

	p.family("resin_build_info", "gauge", "Build information; the value is always 1.")
	p.sample("resin_build_info", map[string]string{
		"version":    info.Version,
		"commit":     info.Commit,
		"go_version": runtime.Version(),
	}, 1)

	if !info.StartedAt.IsZero() {
		p.family("resin_uptime_seconds", "gauge", "Seconds elapsed since the process started.")
		p.sample("resin_uptime_seconds", nil, now.Sub(info.StartedAt).Seconds())
	}

	p.family("resin_go_goroutines", "gauge", "Number of goroutines that currently exist.")
	p.sampleInt("resin_go_goroutines", nil, int64(runtime.NumGoroutine()))

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	p.family("resin_go_memstats_heap_alloc_bytes", "gauge", "Bytes of allocated heap objects.")
	p.sampleInt("resin_go_memstats_heap_alloc_bytes", nil, int64(mem.HeapAlloc))
	p.family("resin_go_memstats_sys_bytes", "gauge", "Total bytes of memory obtained from the OS.")
	p.sampleInt("resin_go_memstats_sys_bytes", nil, int64(mem.Sys))

	if m == nil || m.collector == nil {
		return p.flush()
	}

	snap := m.collector.Snapshot()

	p.family("resin_proxy_ingress_bytes_total", "counter", "Total bytes received from clients.")
	p.sampleInt("resin_proxy_ingress_bytes_total", nil, snap.IngressBytes)
	p.family("resin_proxy_egress_bytes_total", "counter", "Total bytes sent to clients.")
	p.sampleInt("resin_proxy_egress_bytes_total", nil, snap.EgressBytes)

	p.family("resin_requests_total", "counter", "Total proxy requests handled.")
	p.sampleInt("resin_requests_total", nil, snap.Requests)
	p.family("resin_requests_success_total", "counter", "Total proxy requests that completed successfully.")
	p.sampleInt("resin_requests_success_total", nil, snap.SuccessRequests)

	p.family("resin_probe_events_total", "counter", "Total active probe requests, by probe kind.")
	p.sampleInt("resin_probe_events_total", map[string]string{"kind": "egress"}, snap.ProbeEgress)
	p.sampleInt("resin_probe_events_total", map[string]string{"kind": "latency"}, snap.ProbeLatency)

	p.family("resin_connections_inbound", "gauge", "Current inbound TCP connections from clients.")
	p.sampleInt("resin_connections_inbound", nil, snap.InboundConns)
	p.family("resin_connections_outbound", "gauge", "Current outbound TCP connections to targets.")
	p.sampleInt("resin_connections_outbound", nil, snap.OutboundConns)

	var ingressBPS, egressBPS int64
	if m.throughputRing != nil {
		if sample, ok := m.throughputRing.Latest(); ok {
			ingressBPS = sample.IngressBPS
			egressBPS = sample.EgressBPS
		}
	}
	p.family("resin_throughput_bytes_per_second", "gauge", "Current throughput in bytes per second.")
	p.sampleInt("resin_throughput_bytes_per_second", map[string]string{"direction": "ingress"}, ingressBPS)
	p.sampleInt("resin_throughput_bytes_per_second", map[string]string{"direction": "egress"}, egressBPS)

	p.histogram("resin_request_duration_seconds", nil,
		snap.LatencyBuckets, snap.LatencyBinMs, snap.LatencyOverMs,
		"Proxy request latency in seconds, excluding tunnel CONNECT requests.")

	platformSnapshots := m.collector.PlatformSnapshots()
	platformIDs := make([]string, 0, len(platformSnapshots))
	for id := range platformSnapshots {
		platformIDs = append(platformIDs, id)
	}
	sort.Strings(platformIDs)

	p.family("resin_platform_requests_total", "counter", "Total proxy requests handled, by platform.")
	for _, id := range platformIDs {
		p.sampleInt("resin_platform_requests_total", map[string]string{"platform": m.platformLabel(id)},
			platformSnapshots[id].Requests)
	}
	p.family("resin_platform_requests_success_total", "counter", "Total successful proxy requests, by platform.")
	for _, id := range platformIDs {
		p.sampleInt("resin_platform_requests_success_total", map[string]string{"platform": m.platformLabel(id)},
			platformSnapshots[id].SuccessRequests)
	}
	p.family("resin_platform_request_duration_seconds", "histogram",
		"Proxy request latency in seconds, by platform.")
	for _, id := range platformIDs {
		s := platformSnapshots[id]
		p.histogramSamples("resin_platform_request_duration_seconds",
			map[string]string{"platform": m.platformLabel(id)},
			s.LatencyBuckets, s.LatencyBinMs, s.LatencyOverMs)
	}

	stats := m.runtimeStats
	if stats == nil {
		return p.flush()
	}

	p.family("resin_nodes_total", "gauge", "Total nodes in the global pool.")
	p.sampleInt("resin_nodes_total", nil, int64(stats.TotalNodes()))
	p.family("resin_nodes_healthy", "gauge", "Nodes that are healthy and enabled.")
	p.sampleInt("resin_nodes_healthy", nil, int64(stats.HealthyNodes()))
	p.family("resin_egress_ips_total", "gauge", "Distinct egress IPs across all nodes.")
	p.sampleInt("resin_egress_ips_total", nil, int64(stats.EgressIPCount()))
	p.family("resin_egress_ips_healthy", "gauge", "Distinct egress IPs of healthy and enabled nodes.")
	p.sampleInt("resin_egress_ips_healthy", nil, int64(stats.UniqueHealthyEgressIPCount()))

	leases := stats.LeaseCountsByPlatform()
	leaseTotal := 0
	leaseIDs := make([]string, 0, len(leases))
	for id, count := range leases {
		leaseIDs = append(leaseIDs, id)
		leaseTotal += count
	}
	sort.Strings(leaseIDs)

	p.family("resin_leases_total", "gauge", "Total active sticky leases.")
	p.sampleInt("resin_leases_total", nil, int64(leaseTotal))
	p.family("resin_platform_leases", "gauge", "Active sticky leases, by platform.")
	for _, id := range leaseIDs {
		p.sampleInt("resin_platform_leases", map[string]string{"platform": m.platformLabel(id)}, int64(leases[id]))
	}

	p.family("resin_platform_routable_nodes", "gauge", "Routable nodes, by platform.")
	routableIDs := make([]string, 0, len(platformIDs)+len(leaseIDs))
	seen := make(map[string]struct{}, len(platformIDs)+len(leaseIDs))
	for _, id := range append(append([]string(nil), platformIDs...), leaseIDs...) {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		routableIDs = append(routableIDs, id)
	}
	sort.Strings(routableIDs)
	for _, id := range routableIDs {
		if count, ok := stats.RoutableNodeCount(id); ok {
			p.sampleInt("resin_platform_routable_nodes", map[string]string{"platform": m.platformLabel(id)}, int64(count))
		}
	}

	p.family("resin_platform_egress_ips", "gauge", "Distinct egress IPs routable in a platform, by platform.")
	for _, id := range routableIDs {
		if count, ok := stats.PlatformEgressIPCount(id); ok {
			p.sampleInt("resin_platform_egress_ips", map[string]string{"platform": m.platformLabel(id)}, int64(count))
		}
	}

	return p.flush()
}

func (m *Manager) platformLabel(platformID string) string {
	if m != nil && m.runtimeStats != nil {
		if name, ok := m.runtimeStats.PlatformName(platformID); ok && strings.TrimSpace(name) != "" {
			return name
		}
	}
	return platformID
}

type promWriter struct {
	w   *bufio.Writer
	err error
}

func (p *promWriter) flush() error {
	if p.err != nil {
		return p.err
	}
	return p.w.Flush()
}

func (p *promWriter) writeString(s string) {
	if p.err != nil {
		return
	}
	_, p.err = p.w.WriteString(s)
}

func (p *promWriter) family(name, metricType, help string) {
	p.writeString("# HELP ")
	p.writeString(name)
	p.writeString(" ")
	p.writeString(escapeHelp(help))
	p.writeString("\n# TYPE ")
	p.writeString(name)
	p.writeString(" ")
	p.writeString(metricType)
	p.writeString("\n")
}

func (p *promWriter) sample(name string, labels map[string]string, value float64) {
	p.writeMetric(name, labels, formatFloat(value))
}

func (p *promWriter) sampleInt(name string, labels map[string]string, value int64) {
	p.writeMetric(name, labels, strconv.FormatInt(value, 10))
}

func (p *promWriter) writeMetric(name string, labels map[string]string, value string) {
	p.writeString(name)
	if len(labels) > 0 {
		keys := make([]string, 0, len(labels))
		for k := range labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		p.writeString("{")
		for i, k := range keys {
			if i > 0 {
				p.writeString(",")
			}
			p.writeString(k)
			p.writeString(`="`)
			p.writeString(escapeLabel(labels[k]))
			p.writeString(`"`)
		}
		p.writeString("}")
	}
	p.writeString(" ")
	p.writeString(value)
	p.writeString("\n")
}

func (p *promWriter) histogram(name string, labels map[string]string, buckets []int64, binMs, overflowMs int, help string) {
	p.family(name, "histogram", help)
	p.histogramSamples(name, labels, buckets, binMs, overflowMs)
}

func (p *promWriter) histogramSamples(name string, labels map[string]string, buckets []int64, binMs, overflowMs int) {
	if len(buckets) == 0 {
		return
	}
	regular := len(buckets) - 1
	var cumulative int64
	for i := 0; i < regular; i++ {
		cumulative += buckets[i]
		bucketLabels := make(map[string]string, len(labels)+1)
		for k, v := range labels {
			bucketLabels[k] = v
		}
		bucketLabels["le"] = formatSeconds((i + 1) * binMs)
		p.sampleInt(name+"_bucket", bucketLabels, cumulative)
	}
	total := cumulative + buckets[regular]
	infLabels := make(map[string]string, len(labels)+1)
	for k, v := range labels {
		infLabels[k] = v
	}
	infLabels["le"] = "+Inf"
	p.sampleInt(name+"_bucket", infLabels, total)
	p.sampleInt(name+"_count", labels, total)
}

func escapeLabel(value string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		"\n", `\n`,
	)
	return replacer.Replace(value)
}

func escapeHelp(value string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`,
		"\n", `\n`,
	)
	return replacer.Replace(value)
}

func formatFloat(value float64) string {
	return strconv.FormatFloat(value, 'g', -1, 64)
}

func formatSeconds(ms int) string {
	return formatFloat(float64(ms) / 1000)
}
