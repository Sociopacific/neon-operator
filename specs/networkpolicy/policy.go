package networkpolicy

import (
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/specs/storagebroker"
	"oltp.molnett.org/neon-operator/specs/storagecontroller"
)

const (
	clusterLabel   = "molnett.org/cluster"
	componentLabel = "molnett.org/component"
	appNameLabel   = "app.kubernetes.io/name"
)

// Operator-configured storage-plane ports (see specs/<comp>; NOT the upstream defaults).
const (
	pageserverPgPort   int32 = 6400
	pageserverHTTPPort int32 = 9898
	safekeeperPgPort   int32 = 5454
	safekeeperHTTPPort int32 = 7676
	brokerPort         int32 = 50051
)

func tcp(port int32) networkingv1.NetworkPolicyPort {
	p := intstr.IntOrString{Type: intstr.Int, IntVal: port}
	proto := corev1.ProtocolTCP
	return networkingv1.NetworkPolicyPort{Protocol: &proto, Port: &p}
}

// componentPeer selects same-cluster pods of one or more molnett components (pageserver/safekeeper/
// compute). A single component uses matchLabels; several use a matchExpressions In set.
func componentPeer(cluster string, components ...string) networkingv1.NetworkPolicyPeer {
	sel := &metav1.LabelSelector{MatchLabels: map[string]string{clusterLabel: cluster}}
	if len(components) == 1 {
		sel.MatchLabels[componentLabel] = components[0]
	} else {
		sel.MatchExpressions = []metav1.LabelSelectorRequirement{{
			Key:      componentLabel,
			Operator: metav1.LabelSelectorOpIn,
			Values:   components,
		}}
	}
	return networkingv1.NetworkPolicyPeer{PodSelector: sel}
}

// appNamePeer selects storage-controller/broker pods, which carry only app.kubernetes.io/name.
func appNamePeer(name string) networkingv1.NetworkPolicyPeer {
	return networkingv1.NetworkPolicyPeer{
		PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{appNameLabel: name}},
	}
}

// policyLabels stamps identifying metadata on every generated policy so it is consistent with the other
// operator children and can be selected/pruned by label (not just by its deterministic name).
func policyLabels(clusterName string) map[string]string {
	return map[string]string{
		clusterLabel:                   clusterName,
		"app.kubernetes.io/managed-by": "neon-operator",
	}
}

// base builds an ingress-only NetworkPolicy. NOTE on ports: a NetworkPolicy port matches the destination
// pod's CONTAINER port (after Service DNAT), which is correct here only because every storage Service has
// Port == TargetPort == containerPort (specs/<comp>/service.go + statefulset.go). If a future targetPort
// diverges from the container port, these rules must track the CONTAINER port, not the Service port.
func base(cluster *v1alpha1.Cluster, name string, target *metav1.LabelSelector, ingress []networkingv1.NetworkPolicyIngressRule) *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{
		TypeMeta: metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: cluster.Namespace,
			Labels:    policyLabels(cluster.Name),
		},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: *target,
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress:     ingress,
		},
	}
}

// Pageserver: page reads from compute (6400) + HTTP mgmt from the storage controller (9898). There is NO
// peer-pageserver ingress: pageservers never dial each other (secondary/migration go through S3), so
// HTTP-from-storcon-only is correct (unlike safekeeper, see below). The optional gRPC page-service
// (upstream default 51051) is OFF — the operator's pageserver.toml sets no grpc listener and compute has
// no gRPC URL — so 6400 is the only compute ingress; enabling gRPC later needs a matching compute rule.
func Pageserver(cluster *v1alpha1.Cluster) *networkingv1.NetworkPolicy {
	target := &metav1.LabelSelector{MatchLabels: map[string]string{
		clusterLabel:   cluster.Name,
		componentLabel: "pageserver",
	}}
	ingress := []networkingv1.NetworkPolicyIngressRule{
		{
			Ports: []networkingv1.NetworkPolicyPort{tcp(pageserverPgPort)},
			From:  []networkingv1.NetworkPolicyPeer{componentPeer(cluster.Name, "compute")},
		},
		{
			Ports: []networkingv1.NetworkPolicyPort{tcp(pageserverHTTPPort)},
			From:  []networkingv1.NetworkPolicyPeer{appNamePeer(storagecontroller.Name(cluster.Name))},
		},
	}
	return base(cluster, PageserverName(cluster.Name), target, ingress)
}

// Safekeeper: WAL on 5454 from compute (push), pageserver (pull) and safekeeper peers (recovery);
// HTTP on 7676 from the storage controller AND from safekeeper peers. The SK-peer HTTP allowance is
// load-bearing: pull_timeline (storcon-orchestrated SK-set membership migration / timeline seeding on a
// SK that missed the synchronous quorum-create) makes the target safekeeper dial each SOURCE safekeeper's
// HTTP endpoint (upstream safekeeper/src/pull_timeline.rs; http_hosts = peer sk.base_url() = http://host:7676,
// built by storage_controller/src/safekeeper.rs base_url()). The broker-driven peer WAL recovery
// (recovery.rs term-history GET) is a second SK->SK HTTP consumer — currently inert (operator passes no
// --peer-recovery and no --advertise-http, so the broadcast http_connstr self-loops) but it is the same
// edge. Without this peer entry an enforcing CNI silently breaks SK membership operations.
func Safekeeper(cluster *v1alpha1.Cluster) *networkingv1.NetworkPolicy {
	target := &metav1.LabelSelector{MatchLabels: map[string]string{
		clusterLabel:   cluster.Name,
		componentLabel: "safekeeper",
	}}
	ingress := []networkingv1.NetworkPolicyIngressRule{
		{
			Ports: []networkingv1.NetworkPolicyPort{tcp(safekeeperPgPort)},
			From:  []networkingv1.NetworkPolicyPeer{componentPeer(cluster.Name, "compute", "pageserver", "safekeeper")},
		},
		{
			Ports: []networkingv1.NetworkPolicyPort{tcp(safekeeperHTTPPort)},
			From: []networkingv1.NetworkPolicyPeer{
				appNamePeer(storagecontroller.Name(cluster.Name)),
				componentPeer(cluster.Name, "safekeeper"),
			},
		},
	}
	return base(cluster, SafekeeperName(cluster.Name), target, ingress)
}

// Broker: gRPC discovery pub/sub on 50051 from pageservers and safekeepers.
func Broker(cluster *v1alpha1.Cluster) *networkingv1.NetworkPolicy {
	target := &metav1.LabelSelector{MatchLabels: map[string]string{
		appNameLabel: storagebroker.Name(cluster.Name),
	}}
	ingress := []networkingv1.NetworkPolicyIngressRule{
		{
			Ports: []networkingv1.NetworkPolicyPort{tcp(brokerPort)},
			From:  []networkingv1.NetworkPolicyPeer{componentPeer(cluster.Name, "pageserver", "safekeeper")},
		},
	}
	return base(cluster, BrokerName(cluster.Name), target, ingress)
}

// All returns the storage-plane policies in a stable order for reconcile/prune.
func All(cluster *v1alpha1.Cluster) []*networkingv1.NetworkPolicy {
	return []*networkingv1.NetworkPolicy{
		Broker(cluster),
		Pageserver(cluster),
		Safekeeper(cluster),
	}
}
