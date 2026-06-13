package scdbprobe

import (
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"oltp.molnett.org/neon-operator/internal/controlplane/cpdbprobe"
)

var (
	// conformantGauge is 1 when the latest probe found the placement DB conformant, else 0. Alert on 0:
	// a non-durable placement DB risks generation-number loss / S3 attachment conflicts (§8 mode 13).
	conformantGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "neon_scdb_conformant",
		Help: "1 if the storage-controller placement DB passed the conformance probe (§8.2), else 0.",
	}, []string{"cluster", "namespace"})

	// pingLatencyGauge records the probe's round-trip SELECT 1 latency (seconds).
	pingLatencyGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "neon_scdb_probe_ping_seconds",
		Help: "Round-trip latency of the storage-controller placement DB conformance probe (seconds).",
	}, []string{"cluster", "namespace"})

	// syncReplicaGauge is 1 when a synchronous replica is observed (required under HA, §8 mode 13).
	syncReplicaGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "neon_scdb_sync_replica",
		Help: "1 if the storage-controller placement DB has a synchronous replica, else 0.",
	}, []string{"cluster", "namespace"})
)

func init() {
	metrics.Registry.MustRegister(conformantGauge, pingLatencyGauge, syncReplicaGauge)
}

// Export publishes a Result to the metrics registry for the given cluster.
func Export(cluster, namespace string, r cpdbprobe.Result) {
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

// Delete removes a cluster's gauge series — call when the placement DB is undeclared or the cluster is
// deleted, so a stale conformant=1 cannot read as healthy and the series do not leak with churn.
func Delete(cluster, namespace string) {
	conformantGauge.DeleteLabelValues(cluster, namespace)
	syncReplicaGauge.DeleteLabelValues(cluster, namespace)
	pingLatencyGauge.DeleteLabelValues(cluster, namespace)
}
