//go:build contract

// Package contract holds executable contract tests (RFC v1.16 E.1) that run the UNMODIFIED Neon
// proxy from the own-build image against our in-process fixture stub (controlplane.NewStubServer) —
// proving «proxy authenticates and routes through our CP» (Ф0 exit) without kind.
//
// Run: make test-contract  (or: go test -tags contract ./test/contract/ -v)
// Requires: docker, registry localhost:5000 with the own-build images (override via
// E2E_NEON_IMAGE / E2E_COMPUTE_IMAGE_V17 for E.7 candidate bumps). Hidden from `make test` by the
// build tag — it needs docker + own-build images, not a place for the plain unit suite.
//
// E.2 (storcon→CP notify-attach/-safekeepers) and E.3 (compute_ctl→CP /spec + /configure) are
// EXERCISED END-TO-END by the live stand lifecycle gate (make test-e2e-stand / hack/ci/run-gate.sh):
// the real storcon and compute_ctl drive neon-controlplane:8081 and the branch reaches SELECT 1.
// Note this is end-to-end exercise, NOT a contract-level assertion of the notify/spec wire shapes —
// the gate's oracle is SELECT 1 + image provenance, not «storcon called /notify-attach with shape X».
// Contract-level assertion of E.2/E.3 is deferred to task 3.3 (programmable 429/423/5xx). A
// docker-level real-storcon variant was rejected for Ф0 (it notifies only from reconciler threads).
package contract

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"oltp.molnett.org/neon-operator/internal/controlplane"
	"oltp.molnett.org/neon-operator/test/fixtures"
)

const (
	ctPG      = "neon-contract-pg"
	ctProxy   = "neon-contract-proxy"
	pgPort    = "55462"
	proxyPort = "55433"
)

func img(env, def string) string {
	if v := os.Getenv(env); v != "" {
		return v
	}
	return def
}

func run(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}

func cleanup(t *testing.T) { _, _ = run(t, "docker", "rm", "-f", ctPG, ctProxy) }

func waitFor(t *testing.T, what string, timeout time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("%s не готов за %s", what, timeout)
}

// contractHarness brings up: a counting in-process stub, a vanilla PG playing the wake target
// («compute»: SCRAM-hba + a role whose pg_authid verifier == the stub's, verifier-identity §5), and
// the unmodified own-build proxy. Returns a psql(password)→output closure and the call counters.
type harness struct {
	psql      func(endpointish, password string) (string, error)
	acCalls   *atomic.Int64
	wakeCalls *atomic.Int64
	proxyName string
}

// startPG runs the vanilla PG wake target (плеер роли endpoint'а — НЕ Neon-compute; E.1 проверяет
// proxy↔CP + SCRAM pass-through, не Neon-storage); digest-pinned для воспроизводимости.
func startPG(t *testing.T) {
	t.Helper()
	if out, err := run(t, "docker", "run", "-d", "--name", ctPG, "-p", "127.0.0.1:"+pgPort+":5432",
		"-e", "POSTGRES_PASSWORD=bootstrap", "-e", "POSTGRES_HOST_AUTH_METHOD=scram-sha-256",
		"-e", "POSTGRES_INITDB_ARGS=--auth-host=scram-sha-256",
		"postgres@sha256:16bc17c64a573ef34162af9298258d1aec548232985b33ed7b1eac33ba35c229",
		"-c", "password_encryption=scram-sha-256"); err != nil {
		t.Fatalf("pg start: %v\n%s", err, out)
	}
	waitFor(t, "pg", 60*time.Second, func() bool {
		out, err := run(t, "docker", "exec", ctPG, "pg_isready", "-h", "127.0.0.1")
		return err == nil && strings.Contains(out, "accepting")
	})
}

// startStubAndProxy brings up the counting in-process stub and the unmodified own-build proxy
// (auth-backend cplane-v1, no TLS front). Returns the CP-call counters. Shared by E.1 and E.4.
func startStubAndProxy(t *testing.T, fixturesByEndpoint map[string]controlplane.EndpointFixture) (*atomic.Int64, *atomic.Int64) {
	t.Helper()
	storageImg := img("E2E_NEON_IMAGE", "localhost:5000/neon-storage:8f60b04")
	var acCalls, wakeCalls atomic.Int64
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	stub := controlplane.NewStubServer(log, &controlplane.StubConfig{
		BearerToken: "contract-token",
		Endpoints:   fixturesByEndpoint,
	})
	counted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get_endpoint_access_control":
			acCalls.Add(1)
		case "/wake_compute":
			wakeCalls.Add(1)
		}
		stub.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(counted)
	t.Cleanup(srv.Close)

	if out, err := run(t, "docker", "run", "-d", "--name", ctProxy, "--network", "host",
		"--entrypoint", "/usr/local/bin/proxy", storageImg,
		"--auth-backend=cplane-v1", "--auth-endpoint="+srv.URL, "--control-plane-token=contract-token",
		"--proxy", "127.0.0.1:"+proxyPort, "--http", "127.0.0.1:55434", "--mgmt", "127.0.0.1:55435"); err != nil {
		t.Fatalf("proxy start: %v\n%s", err, out)
	}
	waitFor(t, "proxy", 30*time.Second, func() bool {
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+proxyPort, time.Second)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	})
	return &acCalls, &wakeCalls
}

func setup(t *testing.T, fixturesByEndpoint map[string]controlplane.EndpointFixture) *harness {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker недоступен")
	}
	cleanup(t)
	t.Cleanup(func() { cleanup(t) })

	computeImg := img("E2E_COMPUTE_IMAGE_V17", "localhost:5000/neon-compute-node-v17:8f60b04")
	startPG(t)
	acCalls, wakeCalls := startStubAndProxy(t, fixturesByEndpoint)

	psql := func(endpointish, password string) (string, error) {
		return run(t, "docker", "run", "--rm", "--network", "host",
			"--entrypoint", "/usr/local/bin/psql", computeImg,
			fmt.Sprintf("host=127.0.0.1 port=%s user=ctrole dbname=postgres password=%s options=endpoint=%s sslmode=disable", proxyPort, password, endpointish),
			"-tAc", "SELECT 1")
	}
	return &harness{psql: psql, acCalls: acCalls, wakeCalls: wakeCalls, proxyName: ctProxy}
}

func createRole(t *testing.T, verifier string) {
	if out, err := run(t, "docker", "exec", ctPG, "psql", "-U", "postgres", "-c",
		fmt.Sprintf("CREATE ROLE ctrole LOGIN PASSWORD '%s'", verifier)); err != nil {
		t.Fatalf("create role: %v\n%s", err, out)
	}
}

// E.1: happy SCRAM pass-through → wake → SELECT 1; auth-before-wake on a COLD cache; cache hit.
func TestE1AuthRouteCacheContract(t *testing.T) {
	verifier, err := fixtures.NewSCRAMVerifier("contractpass", nil)
	if err != nil {
		t.Fatal(err)
	}
	h := setup(t, map[string]controlplane.EndpointFixture{
		"ep-contract": {Roles: map[string]string{"ctrole": verifier}, Address: "127.0.0.1:" + pgPort},
	})
	createRole(t, verifier)

	// 1. auth-до-wake на ХОЛОДНОМ кэше (порядок критичен — после happy кэши прогреты, ассерт стал бы
	// бессмысленным): неверный пароль ⇒ ac=1, wake=0.
	if out, err := h.psql("ep-contract", "wrongpass"); err == nil {
		t.Fatalf("неверный пароль прошёл: %q", out)
	}
	if h.acCalls.Load() == 0 {
		t.Fatalf("access-control не вызван на холодном кэше")
	}
	if got := h.wakeCalls.Load(); got != 0 {
		t.Fatalf("auth-до-wake нарушен: wake=%d при провале аутентификации", got)
	}

	// 2. happy: SELECT 1
	out, err := h.psql("ep-contract", "contractpass")
	if err != nil || strings.TrimSpace(out) != "1" {
		logs, _ := run(t, "docker", "logs", h.proxyName)
		t.Fatalf("SELECT 1: err=%v out=%q\nproxy:\n%s", err, out, logs)
	}
	if h.wakeCalls.Load() == 0 {
		t.Fatal("wake не вызван на happy-пути")
	}

	// 3. кэш: повтор без новых CP-вызовов
	ac, wake := h.acCalls.Load(), h.wakeCalls.Load()
	if out, err := h.psql("ep-contract", "contractpass"); err != nil || strings.TrimSpace(out) != "1" {
		t.Fatalf("повтор SELECT 1: err=%v out=%q", err, out)
	}
	if h.acCalls.Load() != ac || h.wakeCalls.Load() != wake {
		t.Fatalf("кэш не сработал: ac %d→%d wake %d→%d", ac, h.acCalls.Load(), wake, h.wakeCalls.Load())
	}
}

// E.6-негатив: wake-ответ с server_name ⇒ прокси требует TLS (SslMode::Require) к compute; против
// plaintext-PG коннект обязан УПАСТЬ. Это носитель крипто-идентичности (RFC v1.16 §2/E.6): без
// server_name был бы голый TCP к закэшированному адресу.
func TestE6ServerNameRequiresTLS(t *testing.T) {
	verifier, err := fixtures.NewSCRAMVerifier("contractpass", nil)
	if err != nil {
		t.Fatal(err)
	}
	h := setup(t, map[string]controlplane.EndpointFixture{
		"ep-tls": {
			Roles:      map[string]string{"ctrole": verifier},
			Address:    "127.0.0.1:" + pgPort,
			ServerName: "ep-tls.compute.internal", // ⇒ SslMode::Require
		},
	})
	createRole(t, verifier)

	out, err := h.psql("ep-tls", "contractpass")
	if err == nil && strings.TrimSpace(out) == "1" {
		t.Fatalf("server_name:Some против plaintext-compute не должен пускать SELECT 1, got %q", out)
	}
	// Дискриминирующий оракул (ревью 0.7a F1): «коннект упал» сам по себе ничего не доказывает —
	// сломанный кандидат-прокси упал бы тоже. Проверяем, что упал ИМЕННО на требовании TLS
	// (литерал пина compute/tls.rs:19) ПОСЛЕ успешной аутентификации и wake — иначе E.6-инвариант
	// (server_name ⇒ SslMode::Require) не был задействован.
	logs, _ := run(t, "docker", "logs", h.proxyName)
	if !strings.Contains(logs, "TLS required but not provided") {
		t.Fatalf("коннект упал НЕ на TLS-требовании (E.6 не задействован?):\nproxy logs:\n%s", logs)
	}
	if h.acCalls.Load() == 0 || h.wakeCalls.Load() == 0 {
		t.Fatalf("TLS-отказ должен наступать ПОСЛЕ access-control+wake: ac=%d wake=%d", h.acCalls.Load(), h.wakeCalls.Load())
	}
}
