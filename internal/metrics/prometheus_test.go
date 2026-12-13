package metrics

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

type fakeRuntimeStats struct {
	names map[string]string
}

func (f fakeRuntimeStats) TotalNodes() int                      { return 10 }
func (f fakeRuntimeStats) HealthyNodes() int                    { return 7 }
func (f fakeRuntimeStats) EgressIPCount() int                   { return 6 }
func (f fakeRuntimeStats) UniqueHealthyEgressIPCount() int      { return 4 }
func (f fakeRuntimeStats) CollectNodeEWMAs(string) []float64    { return nil }
func (f fakeRuntimeStats) RoutableNodeCount(string) (int, bool) { return 5, true }
func (f fakeRuntimeStats) PlatformEgressIPCount(string) (int, bool) {
	return 2, true
}

func (f fakeRuntimeStats) LeaseCountsByPlatform() map[string]int {
	return map[string]int{"platform-1": 3}
}

func (f fakeRuntimeStats) PlatformName(platformID string) (string, bool) {
	name, ok := f.names[platformID]
	return name, ok
}

func TestWritePrometheusExposition(t *testing.T) {
	stats := fakeRuntimeStats{names: map[string]string{
		"platform-1": "Default",
		"platform-2": `a"b\c`,
	}}
	mgr := NewManager(ManagerConfig{
		LatencyBinMs:      100,
		LatencyOverflowMs: 3000,
		RuntimeStats:      stats,
	})

	collector := mgr.Collector()
	collector.RecordRequest("platform-1", true, 120, false)
	collector.RecordRequest("platform-1", false, 30, false)
	collector.RecordRequest("platform-2", true, 3100, false)
	collector.RecordTraffic(1024, 2048)
	collector.RecordConnection(ConnInbound, 1)
	collector.RecordConnection(ConnOutbound, 2)
	collector.RecordProbe(ProbeKindEgress)

	var buf bytes.Buffer
	if err := mgr.WritePrometheus(&buf, PromInfo{
		Version:   "v1.2.3",
		Commit:    "abc123",
		StartedAt: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatalf("WritePrometheus: %v", err)
	}
	out := buf.String()

	checks := []string{
		`# TYPE resin_requests_total counter`,
		`resin_requests_total 3`,
		`resin_requests_success_total 2`,
		`resin_proxy_ingress_bytes_total 1024`,
		`resin_proxy_egress_bytes_total 2048`,
		`resin_connections_inbound 1`,
		`resin_connections_outbound 2`,
		`resin_probe_events_total{kind="egress"} 1`,
		`resin_request_duration_seconds_bucket{le="0.1"} 1`,
		`resin_request_duration_seconds_bucket{le="0.2"} 2`,
		`resin_request_duration_seconds_bucket{le="+Inf"} 3`,
		`resin_request_duration_seconds_count 3`,
		`resin_platform_requests_total{platform="Default"} 2`,
		`resin_platform_requests_total{platform="a\"b\\c"} 1`,
		`resin_platform_requests_success_total{platform="Default"} 1`,
		`resin_platform_request_duration_seconds_bucket{le="0.1",platform="Default"} 1`,
		`resin_nodes_total 10`,
		`resin_nodes_healthy 7`,
		`resin_egress_ips_total 6`,
		`resin_egress_ips_healthy 4`,
		`resin_leases_total 3`,
		`resin_platform_leases{platform="Default"} 3`,
		`resin_platform_routable_nodes{platform="Default"} 5`,
		`resin_platform_egress_ips{platform="Default"} 2`,
		`resin_build_info{commit="abc123",go_version="`,
		`version="v1.2.3"`,
		`resin_go_goroutines`,
	}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Fatalf("exposition missing %q\n---\n%s", want, out)
		}
	}

	if strings.HasSuffix(out, "\n\n") {
		t.Fatal("exposition must not end with a blank line")
	}
	if !strings.HasSuffix(out, "\n") {
		t.Fatal("exposition must end with a newline")
	}
}

func TestWritePrometheusWithoutRuntimeStats(t *testing.T) {
	mgr := NewManager(ManagerConfig{LatencyBinMs: 100, LatencyOverflowMs: 3000})

	var buf bytes.Buffer
	if err := mgr.WritePrometheus(&buf, PromInfo{Version: "dev"}); err != nil {
		t.Fatalf("WritePrometheus: %v", err)
	}
	out := buf.String()

	if !strings.Contains(out, `resin_build_info{commit="",go_version=`) {
		t.Fatalf("missing build info: %s", out)
	}
	if strings.Contains(out, "resin_nodes_total") {
		t.Fatal("node gauges must be omitted when runtime stats are unavailable")
	}
	if strings.Contains(out, "resin_uptime_seconds") {
		t.Fatal("uptime must be omitted when StartedAt is zero")
	}
}

func TestPrometheusLabelEscaping(t *testing.T) {
	if got := escapeLabel("a\"b\\c\nd"); got != `a\"b\\c\nd` {
		t.Fatalf("escapeLabel = %q", got)
	}
	if got := escapeHelp("line1\nline2\\x"); got != `line1\nline2\\x` {
		t.Fatalf("escapeHelp = %q", got)
	}
}
