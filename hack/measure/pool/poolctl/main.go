// 1.8/D.13 — генератор крипто-связки и спек-пейлоадов для Empty-пула compute_ctl.
// Самодостаточен: Ed25519-пара (реюз utils.JWTManager — тот же путь, что у манагера), empty-config
// (ComputeConfig{spec:null}+jwks → compute_ctl ждёт в Empty), JWT и полный configure-payload
// (структуры specs/compute; settings-лист скопирован из buildPostgresSettings — он приватен).
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	corev1 "k8s.io/api/core/v1"

	"oltp.molnett.org/neon-operator/specs/compute"
	"oltp.molnett.org/neon-operator/utils"
)

func mustPEM(blockType string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
}

func settings(cluster, tenant, timeline string) []compute.SettingsEntry {
	// копия buildPostgresSettings (specs/compute/spec.go) — приватна в пакете; происхождение отмечено
	return []compute.SettingsEntry{
		{Name: "fsync", Value: "off", Vartype: "bool"},
		{Name: "wal_level", Value: "logical", Vartype: "enum"},
		{Name: "wal_log_hints", Value: "on", Vartype: "bool"},
		{Name: "log_connections", Value: "on", Vartype: "bool"},
		{Name: "port", Value: "55433", Vartype: "integer"},
		{Name: "shared_buffers", Value: "1MB", Vartype: "string"},
		{Name: "max_connections", Value: "100", Vartype: "integer"},
		{Name: "listen_addresses", Value: "0.0.0.0", Vartype: "string"},
		{Name: "max_wal_senders", Value: "10", Vartype: "integer"},
		{Name: "max_replication_slots", Value: "10", Vartype: "integer"},
		{Name: "wal_sender_timeout", Value: "5s", Vartype: "string"},
		{Name: "wal_keep_size", Value: "0", Vartype: "integer"},
		{Name: "password_encryption", Value: "md5", Vartype: "enum"},
		{Name: "restart_after_crash", Value: "off", Vartype: "bool"},
		{Name: "synchronous_standby_names", Value: "walproposer", Vartype: "string"},
		{Name: "shared_preload_libraries", Value: "neon", Vartype: "string"},
		{Name: "neon.safekeepers", Value: fmt.Sprintf(
			"%s-safekeeper-1.neon:5454,%s-safekeeper-2.neon:5454,%s-safekeeper-3.neon:5454",
			cluster, cluster, cluster), Vartype: "string"},
		{Name: "neon.timeline_id", Value: timeline, Vartype: "string"},
		{Name: "neon.tenant_id", Value: tenant, Vartype: "string"},
		{Name: "neon.max_file_cache_size", Value: "1GB", Vartype: "string"},
	}
}

func main() {
	var (
		mode     = flag.String("mode", "", "keys | payload")
		outDir   = flag.String("out", "out/keys", "")
		cluster  = flag.String("cluster", "tlc", "")
		tenant   = flag.String("tenant", "", "")
		timeline = flag.String("timeline", "", "")
		psHost   = flag.String("ps", "tlc-pageserver-31.neon:6400", "")
		computeID = flag.String("compute-id", "pool-claim", "")
	)
	flag.Parse()
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		log.Fatal(err)
	}

	switch *mode {
	case "keys":
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			log.Fatal(err)
		}
		privDER, _ := x509.MarshalPKCS8PrivateKey(priv)
		pubDER, _ := x509.MarshalPKIXPublicKey(pub)
		secret := &corev1.Secret{Data: map[string][]byte{
			"private.pem": mustPEM("PRIVATE KEY", privDER),
			"public.pem":  mustPEM("PUBLIC KEY", pubDER),
		}}
		_ = os.WriteFile(filepath.Join(*outDir, "private.pem"), secret.Data["private.pem"], 0o600)
		_ = os.WriteFile(filepath.Join(*outDir, "public.pem"), secret.Data["public.pem"], 0o644)
		jm, err := utils.NewJWTManagerFromSecret(secret)
		if err != nil {
			log.Fatal(err)
		}
		// empty-config: ComputeConfig{spec:null, compute_ctl_config:{jwks}} → Empty/wait_spec
		emptyCfg := map[string]any{
			"spec":               nil,
			"compute_ctl_config": compute.ComputeCtlConfig{JWKS: &utils.JWKResponse{Keys: []*utils.JWK{jm.ToJWK()}}},
		}
		b, _ := json.MarshalIndent(emptyCfg, "", "  ")
		_ = os.WriteFile(filepath.Join(*outDir, "empty-config.json"), b, 0o644)
		fmt.Println("keys written to", *outDir)
	case "token": // JWT для compute_id (зеркало клеймов манагера — specs/compute/spec.go)
		secret := readSecret(*outDir)
		jm, err := utils.NewJWTManagerFromSecret(secret)
		if err != nil {
			log.Fatal(err)
		}
		now := time.Now()
		tok, err := jm.GenerateToken(map[string]any{
			"compute_id": *computeID, "aud": "compute", "roles": []string{"compute_ctl:admin"},
			"exp": now.Add(2 * time.Hour).Unix(), "iat": now.Unix(), "iss": "pool-harness", "sub": *computeID,
		})
		if err != nil {
			log.Fatal(err)
		}
		fmt.Print(tok)
	case "payload":
		if *tenant == "" || *timeline == "" {
			log.Fatal("-tenant/-timeline обязательны")
		}
		secret := readSecret(*outDir)
		jm, err := utils.NewJWTManagerFromSecret(secret)
		if err != nil {
			log.Fatal(err)
		}
		libpq := "postgres://no_user@" + *psHost
		spec := compute.ComputeSpec{
			FormatVersion:         1.0,
			SuspendTimeoutSeconds: -1, // пул-под не самоусыпляется в окне теста
			Cluster: compute.ClusterConfig{
				ClusterID: *cluster, Name: *cluster,
				Roles: []compute.Role{}, Databases: []any{},
				Settings: settings(*cluster, *tenant, *timeline),
			},
			DeltaOperations:       []any{},
			SafekeeperConnstrings: []string{},
			PageserverConnectionInfo: compute.PageserverConnectionInfo{
				ShardCount: 0,
				Shards: map[string]compute.PageserverShardInfo{
					"0000": {Pageservers: []compute.PageserverShardConnectionInfo{{LibpqURL: &libpq}}},
				},
			},
		}
		payload := map[string]any{
			"spec":               spec,
			"compute_ctl_config": compute.ComputeCtlConfig{JWKS: &utils.JWKResponse{Keys: []*utils.JWK{jm.ToJWK()}}},
		}
		b, _ := json.MarshalIndent(payload, "", "  ")
		fmt.Println(string(b))
	default:
		log.Fatal("usage: -mode keys|token|payload")
	}
}

func readSecret(dir string) *corev1.Secret {
	priv, err := os.ReadFile(filepath.Join(dir, "private.pem"))
	if err != nil {
		log.Fatal(err)
	}
	pub, err := os.ReadFile(filepath.Join(dir, "public.pem"))
	if err != nil {
		log.Fatal(err)
	}
	return &corev1.Secret{Data: map[string][]byte{"private.pem": priv, "public.pem": pub}}
}
