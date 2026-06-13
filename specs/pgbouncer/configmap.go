package pgbouncer

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"oltp.molnett.org/neon-operator/api/v1alpha1"
)

// iniTemplate is the static [pgbouncer] section. The [databases] section and the userlist are
// rendered at startup from the control-plane DB Secret (host/port/dbname/user/password) — see
// deployment.go — because the BYO DB endpoint is not known at spec-generation time.
//
// pool_mode = transaction (§4.4: transaction-mode pooling for all consumers except gate).
// max_prepared_statements > 0 lets protocol-level prepared statements (pgx, P3.1) work under
// transaction pooling (PgBouncer >= 1.21). log_connections = 0: the pin's reference config shows
// logging throttles the pooler under load.
const iniTemplate = `[pgbouncer]
listen_addr = 0.0.0.0
listen_port = 6432
auth_type = scram-sha-256
auth_file = /tmp/pgbouncer/userlist.txt
pool_mode = transaction
max_prepared_statements = 200
default_pool_size = 20
min_pool_size = 0
reserve_pool_size = 5
max_client_conn = 1000
admin_users = postgres
ignore_startup_parameters = extra_float_digits,options
log_connections = 0
log_disconnections = 0
`

// ConfigMap holds the static pgbouncer.ini template mounted read-only into the pod.
func ConfigMap(cluster *v1alpha1.Cluster) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "ConfigMap",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName(cluster.Name),
			Namespace: cluster.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name": Name(cluster.Name),
			},
		},
		Data: map[string]string{
			"pgbouncer.ini.tmpl": iniTemplate,
		},
	}
}
