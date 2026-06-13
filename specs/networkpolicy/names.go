// Package networkpolicy generates the storage-plane NetworkPolicy allowlist (§3.1/§6). The policies are
// ingress-only and cluster-scoped: one per storage-plane component (pageserver, safekeeper, storage
// broker), each selecting ALL instances of that component in the cluster by label and allowing ingress
// only from the peers the upstream traffic matrix actually requires (verified against the pinned Neon
// sources). Ports are the operator's configured ports, NOT the upstream defaults (the operator overrides
// pageserver pg 6400 and storage-controller http 8080). storage-controller ingress is intentionally NOT
// locked down here — its HTTP API is the operator's cross-plane source of truth and is JWT-authed
// (deferred follow-up). Egress is left open (the §3.1 invariant is phrased as ingress allowlisting).
package networkpolicy

func PageserverName(cluster string) string { return cluster + "-pageserver-netpol" }
func SafekeeperName(cluster string) string { return cluster + "-safekeeper-netpol" }
func BrokerName(cluster string) string     { return cluster + "-storage-broker-netpol" }
