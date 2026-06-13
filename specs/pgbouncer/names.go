// Package pgbouncer generates the specs for the PgBouncer that fronts the BYO control-plane
// database (G.8, §4.4). It runs in transaction pooling mode for transaction-mode consumers
// (catalog-API P3.1, compute-config P3.3, operator workers).
//
// INVARIANT (§4.4/§2): gate replicas (P4.4) MUST connect to the control-plane DB over a
// dedicated session connection on the DIRECT DSN, bypassing this pooler — a session-level
// advisory lock (gate leadership) does not survive a transaction-mode pooler. This Service is
// only for transaction-mode consumers; it is not the path for gate.
package pgbouncer

const (
	// Port is the PgBouncer listen port (matches the pin's reference config).
	Port = 6432
)

// Name is the PgBouncer workload/Service name for a cluster.
func Name(clusterName string) string {
	return clusterName + "-pgbouncer"
}

// ConfigMapName is the name of the ConfigMap holding the pgbouncer.ini template.
func ConfigMapName(clusterName string) string {
	return Name(clusterName) + "-config"
}
