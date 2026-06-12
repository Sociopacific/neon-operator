package safekeeper_test

import (
	"strings"
	"testing"

	"k8s.io/utils/ptr"

	"oltp.molnett.org/neon-operator/specs/safekeeper"
	"oltp.molnett.org/neon-operator/test/fixtures"
)

func remoteStorageValue(t *testing.T, args []string) string {
	t.Helper()
	for i, a := range args {
		if a == "--remote-storage" {
			if i+1 >= len(args) {
				t.Fatal("--remote-storage без значения")
			}
			return args[i+1]
		}
	}
	t.Fatal("--remote-storage отсутствует в args")
	return ""
}

// CLI-парсер safekeeper'а (from_toml(s.parse::<toml_edit::Item>())) принимает ТОЛЬКО единичный
// TOML-value: brace-таблица одной строкой. Многострочный документ крашит SK на старте (P1.21 CRITICAL).
func TestRemoteStorageIsInlineTable(t *testing.T) {
	sk := fixtures.NewSafekeeper("sk", "neon", "test-cluster", 0)
	secret := fixtures.NewBucketCredsSecret("test-cluster", "neon")
	secret.Data["BUCKET_NAME"] = []byte("test-bucket\n") // trailing newline из `echo | base64`
	sts := safekeeper.StatefulSet(sk, fixtures.DefaultNeonImage, secret)
	val := remoteStorageValue(t, sts.Spec.Template.Spec.Containers[0].Args)

	if strings.Contains(val, "\n") {
		t.Errorf("значение содержит newline (сломает CLI-парсер): %q", val)
	}
	if !strings.HasPrefix(val, "{") || !strings.HasSuffix(val, "}") {
		t.Errorf("не brace-inline-table: %q", val)
	}
	if !strings.Contains(val, "bucket_name = 'test-bucket'") {
		t.Errorf("trailing newline секрета не оттримлен: %q", val)
	}
}

func TestRemoteStoragePerClusterPrefix(t *testing.T) {
	for _, cluster := range []string{"alpha", "beta"} {
		sk := fixtures.NewSafekeeper("sk", "neon", cluster, 0)
		secret := fixtures.NewBucketCredsSecret(cluster, "neon")
		sts := safekeeper.StatefulSet(sk, fixtures.DefaultNeonImage, secret)
		val := remoteStorageValue(t, sts.Spec.Template.Spec.Containers[0].Args)
		want := "prefix_in_bucket = '" + cluster + "/safekeeper'"
		if !strings.Contains(val, want) {
			t.Errorf("cluster %s: нет %q в %q", cluster, want, val)
		}
	}
}

func TestRemoteStorageEndpointOmittedWhenEmpty(t *testing.T) {
	sk := fixtures.NewSafekeeper("sk", "neon", "c", 0)
	secret := fixtures.NewBucketCredsSecret("c", "neon") // fixture: ключа AWS_ENDPOINT_URL нет
	sts := safekeeper.StatefulSet(sk, fixtures.DefaultNeonImage, secret)
	val := remoteStorageValue(t, sts.Spec.Template.Spec.Containers[0].Args)
	if strings.Contains(val, "endpoint") {
		t.Errorf("endpoint должен опускаться при пустом значении: %q", val)
	}

	secret.Data["AWS_ENDPOINT_URL"] = []byte("http://garage.neon:3900")
	sts = safekeeper.StatefulSet(sk, fixtures.DefaultNeonImage, secret)
	val = remoteStorageValue(t, sts.Spec.Template.Spec.Containers[0].Args)
	if !strings.Contains(val, "endpoint = 'http://garage.neon:3900'") {
		t.Errorf("endpoint должен эмититься при заданном: %q", val)
	}
}

// region/endpoint приходят из TOML; в env — только креды (S3-клиент так читает конфиг, P1.21)
func TestCredentialsEnv(t *testing.T) {
	sk := fixtures.NewSafekeeper("sk", "neon", "c", 0)
	secret := fixtures.NewBucketCredsSecret("c", "neon")
	sts := safekeeper.StatefulSet(sk, fixtures.DefaultNeonImage, secret)
	env := sts.Spec.Template.Spec.Containers[0].Env
	var names []string
	for _, e := range env {
		names = append(names, e.Name)
		if e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil ||
			e.ValueFrom.SecretKeyRef.Name != "c-bucket-creds" {
			t.Errorf("env %s не из bucket-секрета", e.Name)
		}
	}
	want := []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("env = %v, ожидалось ровно %v", names, want)
	}
}

func TestMaxTimelineDiskUsageArg(t *testing.T) {
	sk := fixtures.NewSafekeeper("sk", "neon", "c", 0)
	secret := fixtures.NewBucketCredsSecret("c", "neon")
	sts := safekeeper.StatefulSet(sk, fixtures.DefaultNeonImage, secret)
	for _, a := range sts.Spec.Template.Spec.Containers[0].Args {
		if strings.Contains(a, "max-timeline-disk-usage-bytes") {
			t.Errorf("флаг не должен эмититься без поля: %q", a)
		}
	}

	sk.Spec.MaxTimelineDiskUsageBytes = ptr.To(int64(268435456))
	sts = safekeeper.StatefulSet(sk, fixtures.DefaultNeonImage, secret)
	found := false
	for _, a := range sts.Spec.Template.Spec.Containers[0].Args {
		if a == "--max-timeline-disk-usage-bytes=268435456" {
			found = true
		}
	}
	if !found {
		t.Errorf("ожидался --max-timeline-disk-usage-bytes=268435456 в args: %v",
			sts.Spec.Template.Spec.Containers[0].Args)
	}
}
