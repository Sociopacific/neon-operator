package controller

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/internal/controlplane/cpdbprobe"
	"oltp.molnett.org/neon-operator/specs/pgbouncer"
)

// probeState distinguishes "no CP-DB declared" (drop the condition) from "secret temporarily
// unreadable" (hold Unknown, do not flap the condition on an apiserver blip) from "probed".
type probeState int

const (
	probeNotConfigured probeState = iota
	probeSecretUnavailable
	probeDone
)

// probeInterval is the cadence of the continuous conformance-probe (§4.4): the cluster reconcile
// requeues at this interval so the probe runs even without spec changes.
const probeInterval = 30 * time.Second

// probeTimeout bounds a single probe so an unreachable CP-DB cannot wedge a reconcile.
const probeTimeout = 3 * time.Second

// dbEndpoint is a normalized host:port used to compare the two BYO databases for colocation.
type dbEndpoint struct {
	host string
	port string
}

func (e dbEndpoint) String() string { return net.JoinHostPort(e.host, e.port) }

// parsePostgresURI extracts host:port from a libpq/URI DSN (the storage controller's placement-DB
// secret stores a single "uri" value, e.g. postgres://user:pass@host:5432/db). Port defaults to
// 5432 when absent (PostgreSQL default).
func parsePostgresURI(uri string) (dbEndpoint, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return dbEndpoint{}, fmt.Errorf("parse placement-db uri: %w", err)
	}
	host := u.Hostname()
	if host == "" {
		return dbEndpoint{}, fmt.Errorf("placement-db uri has no host")
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	return dbEndpoint{host: host, port: port}, nil
}

// controlPlaneEndpoint builds the endpoint from the control-plane DB secret's discrete keys
// (host/port). Port defaults to 5432 when the key is empty.
func controlPlaneEndpoint(host, port string) (dbEndpoint, error) {
	if host == "" {
		return dbEndpoint{}, fmt.Errorf("control-plane db secret has no host")
	}
	if port == "" {
		port = "5432"
	}
	return dbEndpoint{host: host, port: port}, nil
}

// normalizeHost folds common aliases so colocation comparison is less trivially evaded: lowercase
// and strip a trailing dot, and map the loopback spellings together. This is a coarse heuristic
// (§3.1) — it does NOT resolve DNS, so two distinct names for the same address still evade it.
func normalizeHost(h string) string {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if h == "localhost" || h == "::1" {
		return "127.0.0.1"
	}
	return h
}

// colocated reports whether the two endpoints share the same host:port (§3.1 — collapses the
// independent §8.2/§8.3 failure domains into one).
func colocated(placement, controlPlane dbEndpoint) bool {
	return normalizeHost(placement.host) == normalizeHost(controlPlane.host) && placement.port == controlPlane.port
}

func (r *ClusterReconciler) readSecretData(ctx context.Context, name, namespace string) (map[string][]byte, error) {
	var s corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, &s); err != nil {
		return nil, err
	}
	return s.Data, nil
}

// evaluateColocation compares the placement DB (storage controller) and the control-plane DB by
// host:port. evaluated is false (condition skipped) when either DB is undeclared or its secret
// cannot be read/parsed yet — colocation detection is a best-effort production-readiness warning,
// not a gate. When evaluated, message explains the verdict.
func (r *ClusterReconciler) evaluateColocation(ctx context.Context, cluster *neonv1alpha1.Cluster) (evaluated, isColocated bool, message string) {
	cpSel := cluster.Spec.ControlPlaneDatabaseSecret
	scSel := cluster.Spec.StorageControllerDatabaseSecret
	if cpSel == nil || scSel == nil {
		return false, false, ""
	}

	scData, err := r.readSecretData(ctx, scSel.Name, cluster.Namespace)
	if err != nil {
		return false, false, ""
	}
	placement, err := parsePostgresURI(string(scData[scSel.Key]))
	if err != nil {
		return false, false, ""
	}

	cpData, err := r.readSecretData(ctx, cpSel.Name, cluster.Namespace)
	if err != nil {
		return false, false, ""
	}
	cp, err := controlPlaneEndpoint(string(cpData["host"]), string(cpData["port"]))
	if err != nil {
		return false, false, ""
	}

	// Misconfiguration guard: the CP-DB host must not be the in-cluster pooler that fronts it —
	// that would route the control plane (and this probe) through PgBouncer in front of the CP-DB,
	// a loop. Surface it as a (True) warning, distinct message.
	if normalizeHost(cp.host) == pgbouncer.Name(cluster.Name) {
		return true, true, fmt.Sprintf("control-plane DB host %q is the in-cluster PgBouncer Service that fronts it — this loops the control plane through its own pooler; point the CP-DB secret at the real database", cp.host)
	}

	if colocated(placement, cp) {
		return true, true, fmt.Sprintf("control-plane DB and placement DB share %s — failure domains §8.2/§8.3 are collapsed; separate instances are recommended for production (§3.1)", cp)
	}
	return true, false, fmt.Sprintf("control-plane DB (%s) and placement DB (%s) are on separate instances", cp, placement)
}

// probeControlPlaneDB runs one conformance-probe pass against the BYO CP-DB. The probe is bounded by
// probeTimeout so an unreachable DB cannot wedge the reconcile; a connection failure is reported as
// a (non-conformant) Result, not skipped. The returned state distinguishes "undeclared" (caller
// drops the condition + clears metrics) from "secret temporarily unreadable" (caller holds Unknown,
// so an apiserver blip does not flap the condition).
func (r *ClusterReconciler) probeControlPlaneDB(ctx context.Context, cluster *neonv1alpha1.Cluster) (probeState, cpdbprobe.Result) {
	cpSel := cluster.Spec.ControlPlaneDatabaseSecret
	if cpSel == nil {
		return probeNotConfigured, cpdbprobe.Result{}
	}
	data, err := r.readSecretData(ctx, cpSel.Name, cluster.Namespace)
	if err != nil {
		return probeSecretUnavailable, cpdbprobe.Result{}
	}

	dsn := cpdbprobe.DSN(
		string(data["host"]), string(data["port"]), string(data["dbname"]),
		string(data["user"]), string(data["password"]), string(data["sslmode"]),
	)
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	res := cpdbprobe.Probe(pctx, dsn)
	cpdbprobe.Export(cluster.Name, cluster.Namespace, res)
	return probeDone, res
}
