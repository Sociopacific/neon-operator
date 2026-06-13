package cpdbprobe

import (
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	// conformantGauge is 1 when the latest probe found the CP-DB conformant, else 0. Alert on 0
	// (§4.5: degradation of the BYO DBA contour visible before an incident).
	conformantGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "neon_cpdb_conformant",
		Help: "1 if the control-plane DB passed the conformance probe (§4.4), else 0.",
	}, []string{"cluster", "namespace"})

	// pingLatencyGauge records the probe's round-trip SELECT 1 latency (seconds). The full per-class
	// p99 profile lives in the measurement harness (D.12); this is the lightweight runtime signal.
	pingLatencyGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "neon_cpdb_probe_ping_seconds",
		Help: "Round-trip latency of the control-plane DB conformance probe (seconds).",
	}, []string{"cluster", "namespace"})

	// syncReplicaGauge is 1 when a synchronous replica is observed (required under HA, §4.4).
	syncReplicaGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "neon_cpdb_sync_replica",
		Help: "1 if the control-plane DB has a synchronous replica, else 0.",
	}, []string{"cluster", "namespace"})
)

func init() {
	metrics.Registry.MustRegister(conformantGauge, pingLatencyGauge, syncReplicaGauge)
}

// Export publishes a Result to the metrics registry for the given cluster.
func Export(cluster, namespace string, r Result) {
	b := func(v bool) float64 {
		if v {
			return 1
		}
		return 0
	}
	conformantGauge.WithLabelValues(cluster, namespace).Set(b(r.Conformant))
	syncReplicaGauge.WithLabelValues(cluster, namespace).Set(b(r.HASyncReplica()))
	pingLatencyGauge.WithLabelValues(cluster, namespace).Set(r.PingLatency.Seconds())
}

// Delete removes a cluster's gauge series — call when the CP-DB is undeclared or the cluster is
// deleted, so a stale conformant=1 cannot read as healthy for a contour no longer probed, and the
// series do not leak with cluster churn.
func Delete(cluster, namespace string) {
	conformantGauge.DeleteLabelValues(cluster, namespace)
	syncReplicaGauge.DeleteLabelValues(cluster, namespace)
	pingLatencyGauge.DeleteLabelValues(cluster, namespace)
}
