package pgbouncer

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"

	"oltp.molnett.org/neon-operator/api/v1alpha1"
)

// renderScript builds the runtime pgbouncer.ini ([databases] appended to the mounted static
// template) and the userlist from the control-plane DB Secret env, then execs PgBouncer. The
// password is read from the environment (not argv), so it does not leak into the process table.
// Plaintext in userlist.txt is accepted by PgBouncer for scram-sha-256 client auth; a literal
// double-quote inside a userlist value must be doubled ("") — sed escapes user and password so
// a BYO credential containing " does not produce a malformed line / silent SASL failure.
const renderScript = `set -e
mkdir -p /tmp/pgbouncer
cp /etc/pgbouncer-tmpl/pgbouncer.ini.tmpl /tmp/pgbouncer/pgbouncer.ini
{
  echo ""
  echo "[databases]"
  echo "cpdb = host=$CPDB_HOST port=$CPDB_PORT dbname=$CPDB_DBNAME"
} >> /tmp/pgbouncer/pgbouncer.ini
esc_user=$(printf '%s' "$CPDB_USER" | sed 's/"/""/g')
esc_pass=$(printf '%s' "$CPDB_PASSWORD" | sed 's/"/""/g')
printf '"%s" "%s"\n' "$esc_user" "$esc_pass" > /tmp/pgbouncer/userlist.txt
exec pgbouncer /tmp/pgbouncer/pgbouncer.ini
`

// dbEnv wires a control-plane DB Secret key into an env var.
func dbEnv(name, secretName, key string) corev1.EnvVar {
	return corev1.EnvVar{
		Name: name,
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
				Key:                  key,
			},
		},
	}
}

// Deployment runs PgBouncer (transaction mode) in front of the BYO control-plane DB. image is
// the resolved compute-node image (the pin ships PgBouncer there); the controller resolves it.
// cpdbSecretRevision is the CP-DB Secret's resourceVersion, stamped into a pod-template annotation
// so that rotating the credentials (which the entrypoint reads only at startup) rolls the pod.
func Deployment(cluster *v1alpha1.Cluster, image, cpdbSecretRevision string) *appsv1.Deployment {
	name := Name(cluster.Name)
	secretName := cluster.Spec.ControlPlaneDatabaseSecret.Name
	labels := map[string]string{"app.kubernetes.io/name": name}
	podAnnotations := map[string]string{
		"neon.oltp.molnett.org/cpdb-secret-revision": cpdbSecretRevision,
	}

	return &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "apps/v1",
			Kind:       "Deployment",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: cluster.Namespace,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To(int32(1)),
			Strategy: appsv1.DeploymentStrategy{
				Type: appsv1.RollingUpdateDeploymentStrategyType,
			},
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels, Annotations: podAnnotations},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:            "pgbouncer",
							Image:           image,
							ImagePullPolicy: corev1.PullIfNotPresent,
							Command:         []string{"sh", "-c", renderScript},
							Env: []corev1.EnvVar{
								dbEnv("CPDB_HOST", secretName, "host"),
								dbEnv("CPDB_PORT", secretName, "port"),
								dbEnv("CPDB_DBNAME", secretName, "dbname"),
								dbEnv("CPDB_USER", secretName, "user"),
								dbEnv("CPDB_PASSWORD", secretName, "password"),
							},
							Ports: []corev1.ContainerPort{
								{Name: "pgbouncer", ContainerPort: Port},
							},
							// TCP probes on the listen port: the entrypoint renders config then
							// execs pgbouncer, so "container running" != "accepting connections".
							// Readiness gates Service endpoints; liveness restarts a wedged render.
							ReadinessProbe: &corev1.Probe{
								ProbeHandler: corev1.ProbeHandler{
									TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt(Port)},
								},
								InitialDelaySeconds: 2,
								PeriodSeconds:       5,
							},
							LivenessProbe: &corev1.Probe{
								ProbeHandler: corev1.ProbeHandler{
									TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt(Port)},
								},
								InitialDelaySeconds: 10,
								PeriodSeconds:       10,
								FailureThreshold:    6,
							},
							VolumeMounts: []corev1.VolumeMount{
								{Name: "config", MountPath: "/etc/pgbouncer-tmpl", ReadOnly: true},
								{Name: "render", MountPath: "/tmp/pgbouncer"},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "config",
							VolumeSource: corev1.VolumeSource{
								ConfigMap: &corev1.ConfigMapVolumeSource{
									LocalObjectReference: corev1.LocalObjectReference{
										Name: ConfigMapName(cluster.Name),
									},
								},
							},
						},
						{
							Name:         "render",
							VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
						},
					},
				},
			},
		},
	}
}
