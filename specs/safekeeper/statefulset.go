package safekeeper

import (
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/specs/storagebroker"
)

const storageVolumeName = "safekeeper-storage"

// remoteStorageArg renders the --remote-storage value as a SINGLE-LINE TOML inline table.
// The safekeeper CLI parses the flag via from_toml(s.parse::<toml_edit::Item>()), which accepts
// only a single TOML value (brace inline table) — a multi-line TOML document crashes it on boot.
// Values are TrimSpace'd (trailing newline from `echo | base64` would corrupt the literal);
// endpoint is omitted when empty (AWS); prefix is per-cluster to isolate clusters and components
// sharing one bucket.
func remoteStorageArg(sk *v1alpha1.Safekeeper, bucketSecret *corev1.Secret) string {
	bucket := strings.TrimSpace(string(bucketSecret.Data["BUCKET_NAME"]))
	region := strings.TrimSpace(string(bucketSecret.Data["AWS_REGION"]))
	endpoint := strings.TrimSpace(string(bucketSecret.Data["AWS_ENDPOINT_URL"]))
	parts := []string{
		fmt.Sprintf("bucket_name = '%s'", bucket),
		fmt.Sprintf("bucket_region = '%s'", region),
		fmt.Sprintf("prefix_in_bucket = '%s/safekeeper'", sk.Spec.Cluster),
	}
	if endpoint != "" {
		parts = append(parts, fmt.Sprintf("endpoint = '%s'", endpoint))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

func StatefulSet(sk *v1alpha1.Safekeeper, image string, bucketSecret *corev1.Secret) *appsv1.StatefulSet {
	name := Name(sk)
	lbls := labels(sk)

	pvc := corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:   storageVolumeName,
			Labels: lbls,
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse(sk.Spec.StorageConfig.Size),
				},
			},
			StorageClassName: sk.Spec.StorageConfig.StorageClass,
		},
	}

	return &appsv1.StatefulSet{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "apps/v1",
			Kind:       "StatefulSet",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: sk.Namespace,
			Labels:    lbls,
		},
		Spec: appsv1.StatefulSetSpec{
			Replicas:    ptr.To(int32(1)),
			ServiceName: HeadlessName(sk),
			Selector: &metav1.LabelSelector{
				MatchLabels: selectorLabels(sk),
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: lbls,
				},
				Spec: podSpec(sk, image, name, bucketSecret),
			},
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{pvc},
		},
	}
}

func podSpec(sk *v1alpha1.Safekeeper, image, serviceName string, bucketSecret *corev1.Secret) corev1.PodSpec {
	args := []string{
		fmt.Sprintf("--id=%d", sk.Spec.ID),
		"--broker-endpoint=" + storagebroker.URL(sk.Spec.Cluster),
		"--listen-pg=0.0.0.0:5454",
		"--listen-http=0.0.0.0:7676",
		fmt.Sprintf("--advertise-pg=%s:5454", serviceName),
		"--datadir", "/data",
		"--remote-storage", remoteStorageArg(sk, bucketSecret),
	}
	if v := sk.Spec.MaxTimelineDiskUsageBytes; v != nil && *v > 0 {
		args = append(args, fmt.Sprintf("--max-timeline-disk-usage-bytes=%d", *v))
	}
	return corev1.PodSpec{
		SecurityContext: &corev1.PodSecurityContext{
			RunAsUser:  ptr.To(int64(1000)),
			RunAsGroup: ptr.To(int64(1000)),
			FSGroup:    ptr.To(int64(1000)),
		},
		Containers: []corev1.Container{
			{
				Name:    "safekeeper",
				Image:   image,
				Command: []string{"/usr/local/bin/safekeeper"},
				Args:    args,
				// region/endpoint приходят из TOML --remote-storage; в env только креды (P1.21)
				Env: []corev1.EnvVar{
					bucketEnv("AWS_ACCESS_KEY_ID", sk),
					bucketEnv("AWS_SECRET_ACCESS_KEY", sk),
				},
				Ports: []corev1.ContainerPort{
					{ContainerPort: 5454},
					{ContainerPort: 7676},
				},
				VolumeMounts: []corev1.VolumeMount{
					{Name: storageVolumeName, MountPath: "/data"},
				},
			},
		},
	}
}

func bucketEnv(key string, sk *v1alpha1.Safekeeper) corev1.EnvVar {
	return corev1.EnvVar{
		Name: key,
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: sk.Spec.BucketCredentialsSecret.Name,
				},
				Key: key,
			},
		},
	}
}
