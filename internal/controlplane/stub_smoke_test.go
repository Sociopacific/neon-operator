//go:build smoke

package controlplane

// Live-smoke стаба против НЕМОДИФИЦИРОВАННОГО прокси из own-build образа (выход Ф0: «прокси
// аутентифицирует и маршрутизирует через наш стаб»). Запуск вручную/в 0.7-CI:
//
//	go test -tags smoke -run TestLiveSmoke ./internal/controlplane/ -v
//
// Требует: docker, registry localhost:5000 с neon-storage:8f60b04, свободные порты 5546x/55433.
// Оракул корректности SCRAM-генератора фикстур — сам хендшейк (см. test/fixtures/scram.go).

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"oltp.molnett.org/neon-operator/test/fixtures"
)

const (
	smokePG    = "neon-stub-smoke-pg"
	smokeProxy = "neon-stub-smoke-proxy"
	pgPort     = "55462"
	proxyPort  = "55433"
)

// own-build образы переопределяемы (E.7 candidate-прогоны 0.7; теги мутабельны — дефолты совпадают с
// upstream-pin.md). storage несёт proxy, compute — psql.
func smokeImg(env, def string) string {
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

func cleanupContainers(t *testing.T) {
	_, _ = run(t, "docker", "rm", "-f", smokePG, smokeProxy)
}

func TestLiveSmoke(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker недоступен")
	}
	cleanupContainers(t)
	t.Cleanup(func() { cleanupContainers(t) })

	verifier, err := fixtures.NewSCRAMVerifier("smokepass", nil)
	if err != nil {
		t.Fatal(err)
	}

	// «compute» = голый PG со SCRAM и ролью, чей pg_authid-верификатор == верификатору стаба
	// (verifier-identity инвариант §5; PG принимает пре-хешированный верификатор как PASSWORD-литерал)
	if out, err := run(t, "docker", "run", "-d", "--name", smokePG, "-p", "127.0.0.1:"+pgPort+":5432",
		"-e", "POSTGRES_PASSWORD=bootstrap", "-e", "POSTGRES_HOST_AUTH_METHOD=scram-sha-256",
		"-e", "POSTGRES_INITDB_ARGS=--auth-host=scram-sha-256",
		"postgres@sha256:16bc17c64a573ef34162af9298258d1aec548232985b33ed7b1eac33ba35c229",
		"-c", "password_encryption=scram-sha-256"); err != nil {
		t.Fatalf("pg start: %v\n%s", err, out)
	}
	waitFor(t, "pg", 60*time.Second, func() bool {
		out, err := run(t, "docker", "exec", smokePG, "pg_isready", "-h", "127.0.0.1")
		return err == nil && strings.Contains(out, "accepting")
	})
	if out, err := run(t, "docker", "exec", smokePG, "psql", "-U", "postgres", "-c",
		fmt.Sprintf("CREATE ROLE smokerole LOGIN PASSWORD '%s'", verifier)); err != nil {
		t.Fatalf("create role: %v\n%s", err, out)
	}

	// стаб с подсчётом CP-вызовов (для ассертов auth-до-wake и кэша)
	var acCalls, wakeCalls atomic.Int64
	stub := &StubConfig{
		BearerToken: "smoke-token",
		Endpoints: map[string]EndpointFixture{
			"ep-smoke": {
				Roles:   map[string]string{"smokerole": verifier},
				Address: "127.0.0.1:" + pgPort,
			},
		},
	}
	mux := http.NewServeMux()
	addRoutes(mux, createTestLogger(), nil, "", stub)
	counted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get_endpoint_access_control":
			acCalls.Add(1)
		case "/wake_compute":
			wakeCalls.Add(1)
		}
		mux.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(counted)
	defer srv.Close()

	// немодифицированный прокси из own-build образа, host networking (флаги — RFC E.1/0.7-research)
	storageImg := smokeImg("E2E_NEON_IMAGE", "localhost:5000/neon-storage:8f60b04")
	computeImg := smokeImg("E2E_COMPUTE_IMAGE_V17", "localhost:5000/neon-compute-node-v17:8f60b04")
	if out, err := run(t, "docker", "run", "-d", "--name", smokeProxy, "--network", "host",
		"--entrypoint", "/usr/local/bin/proxy", storageImg,
		"--auth-backend=cplane-v1", "--auth-endpoint="+srv.URL,
		"--control-plane-token=smoke-token",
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

	// psql с ХОСТА через docker run --network host (psql есть в compute-образе)
	psql := func(password string) (string, error) {
		return run(t, "docker", "run", "--rm", "--network", "host",
			"--entrypoint", "/usr/local/bin/psql", computeImg,
			fmt.Sprintf("host=127.0.0.1 port=%s user=smokerole dbname=postgres password=%s options=endpoint=ep-smoke sslmode=disable", proxyPort, password),
			"-tAc", "SELECT 1")
	}

	// 1. auth-до-wake на ХОЛОДНОМ кэше — порядок критичен: после happy-пути project_info/node_info
	// прогреты, и счётчик wake не сдвинулся бы независимо от поведения прокси (ассерт стал бы
	// бессмысленным). Неверный пароль ПЕРВЫМ: ac=1 (тянет верификатор), SCRAM падает локально,
	// wake НЕ вызывается.
	if out, err := psql("wrongpass"); err == nil {
		t.Fatalf("неверный пароль прошёл: %q", out)
	}
	if got := acCalls.Load(); got == 0 {
		t.Fatalf("access-control не вызван на холодном кэше: ac=%d", got)
	}
	if got := wakeCalls.Load(); got != 0 {
		t.Fatalf("auth-до-wake нарушен: wake вызван при провале аутентификации (wake=%d)", got)
	}

	// 2. happy path: верный пароль → SCRAM pass-through → wake → SELECT 1
	out, err := psql("smokepass")
	if err != nil || strings.TrimSpace(out) != "1" {
		logs, _ := run(t, "docker", "logs", smokeProxy)
		t.Fatalf("SELECT 1 через прокси: err=%v out=%q\nproxy logs:\n%s", err, out, logs)
	}
	if wakeCalls.Load() == 0 {
		t.Fatalf("wake не вызван на happy-пути: wake=%d", wakeCalls.Load())
	}

	// 3. кэш: повторный коннект без новых CP-вызовов
	acBefore, wakeBefore := acCalls.Load(), wakeCalls.Load()
	if out, err := psql("smokepass"); err != nil || strings.TrimSpace(out) != "1" {
		t.Fatalf("повторный SELECT 1: err=%v out=%q", err, out)
	}
	if acCalls.Load() != acBefore || wakeCalls.Load() != wakeBefore {
		t.Fatalf("кэш не сработал: ac %d→%d, wake %d→%d", acBefore, acCalls.Load(), wakeBefore, wakeCalls.Load())
	}
}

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
