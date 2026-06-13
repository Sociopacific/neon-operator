package pgbouncer

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"oltp.molnett.org/neon-operator/api/v1alpha1"
)

// Service exposes the transaction-mode pooler on Port. NOT the path for gate (see package doc).
func Service(cluster *v1alpha1.Cluster) *corev1.Service {
	name := Name(cluster.Name)

	return &corev1.Service{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "Service",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: cluster.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name": name,
			},
		},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{
				"app.kubernetes.io/name": name,
			},
			Ports: []corev1.ServicePort{
				{
					Name:       "pgbouncer",
					Port:       Port,
					TargetPort: intstr.FromInt(Port),
				},
			},
		},
	}
}
