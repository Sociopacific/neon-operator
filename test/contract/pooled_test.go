//go:build contract

// SCRAM pass-through through PgBouncer — executable body of RFC v1.16 D.11 / contract E.4
// (drift-CI hookup deferred to task 5.4). Extends the E.1 harness by inserting the pin's PgBouncer
// (1.24.1, from the own-build compute image) between proxy and the verifier-identity PG, then
// exercises the §5 verifier-identity invariant as a works/breaks matrix:
//
//	client → proxy (reconstructs ClientKey) → PgBouncer (auth_file, NOT auth_query) → PG (pg_authid)
//
// Scoped OUT (see docs/plans/1.5.md, владельцы явные): TLS proxy front + полный client→TLS-proxy→
// pooled channel-binding (5.x); SQL+storePasswords rotation (neon ext — stand/5.4); apply_spec_sql
// verifier inject (стенд e2e покрывает); полная каталожная §4.1-семантика наследования (3.2);
// #1157 TLS-RELOAD (рецикл TLS-server-коннектов при неизменном TLS-конфиге; перенесён из 1.4 —
// требует TLS на хопе пулер→compute, живёт на стенде 5.x); старый pooled-клиент после ротации
// ломается на РОСТЕ пула (новые server-коннекты от старых ключей) — следствие §5, замер/политика 5.x.
package contract

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"oltp.molnett.org/neon-operator/internal/controlplane"
	"oltp.molnett.org/neon-operator/test/fixtures"
)

const (
	ctPgb    = "neon-contract-pgbouncer"
	pgbPort  = "55470"
	pgbAdmin = "pgbouncer" // admin database
)

func pooledCleanup(t *testing.T) { _, _ = run(t, "docker", "rm", "-f", ctPG, ctProxy, ctPgb) }

// startPgBouncer launches the pin's pgbouncer (own-build compute image) in front of ctPG.
// userlist: lines `"role" "SCRAM-SHA-256$..."`. forcedUser != "" injects `user=` into the
// [databases] line (the #1461 forced-user case). Returns an admin-console exec closure.
func startPgBouncer(t *testing.T, computeImg, userlist, forcedUser string) (func(sql string) (string, error), string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "userlist.txt"), []byte(userlist), 0o644); err != nil {
		t.Fatal(err)
	}
	dbLine := "postgres = host=127.0.0.1 port=" + pgPort + " dbname=postgres"
	if forcedUser != "" {
		dbLine += " user=" + forcedUser
	}
	ini := fmt.Sprintf(`[databases]
%s
[pgbouncer]
listen_addr = 127.0.0.1
listen_port = %s
unix_socket_dir =
auth_type = scram-sha-256
auth_file = /cfg/userlist.txt
pool_mode = transaction
max_client_conn = 100
default_pool_size = 5
admin_users = ctrole
ignore_startup_parameters = extra_float_digits,options
log_connections = 1
log_disconnections = 0
`, dbLine, pgbPort)
	if err := os.WriteFile(filepath.Join(dir, "pgbouncer.ini"), []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := run(t, "docker", "run", "-d", "--name", ctPgb, "--network", "host",
		"-v", dir+":/cfg:ro", "--entrypoint", "/usr/local/bin/pgbouncer", computeImg,
		"/cfg/pgbouncer.ini"); err != nil {
		t.Fatalf("pgbouncer start: %v\n%s", err, out)
	}
	waitFor(t, "pgbouncer", 30*time.Second, func() bool {
		out, err := run(t, "docker", "logs", ctPgb)
		return err == nil && strings.Contains(out, "listening on")
	})
	// admin console: psql from the same image, via ctrole (admin_users); password is the SCRAM
	// secret's password — but admin auth also goes through scram, so use ctrole's password.
	adminExec := func(sql string) (string, error) {
		return run(t, "docker", "run", "--rm", "--network", "host", "--entrypoint",
			"/usr/local/bin/psql", computeImg,
			fmt.Sprintf("host=127.0.0.1 port=%s user=ctrole dbname=%s password=%s sslmode=disable",
				pgbPort, pgbAdmin, "contractpass"),
			"-tAc", sql)
	}
	return adminExec, dir
}

func userlistLine(role, verifier string) string {
	return fmt.Sprintf("%q %q\n", role, verifier)
}

// pooledHarness mirrors `harness` but the stub's wake address points at PgBouncer, not PG.
type pooledHarness struct {
	psql       func(endpointish, password string) (string, error)
	pgbAdmin   func(sql string) (string, error)
	acCalls    *atomic.Int64
	wakeCalls  *atomic.Int64
	proxyName  string
	computeImg string
	cfgDir     string
}

func setupPooled(t *testing.T, fixturesByEndpoint map[string]controlplane.EndpointFixture, userlist, forcedUser string) *pooledHarness {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker недоступен")
	}
	pooledCleanup(t)
	t.Cleanup(func() { pooledCleanup(t) })

	computeImg := img("E2E_COMPUTE_IMAGE_V17", "localhost:5000/neon-compute-node-v17:8f60b04")
	startPG(t)
	pgbAdminExec, cfgDir := startPgBouncer(t, computeImg, userlist, forcedUser)

	ac, wake := startStubAndProxy(t, fixturesByEndpoint)

	psql := func(endpointish, password string) (string, error) {
		return run(t, "docker", "run", "--rm", "--network", "host",
			"--entrypoint", "/usr/local/bin/psql", computeImg,
			fmt.Sprintf("host=127.0.0.1 port=%s user=ctrole dbname=postgres password=%s options=endpoint=%s sslmode=disable", proxyPort, password, endpointish),
			"-tAc", "SELECT 1")
	}
	return &pooledHarness{psql: psql, pgbAdmin: pgbAdminExec, acCalls: ac, wakeCalls: wake, proxyName: ctProxy, computeImg: computeImg, cfgDir: cfgDir}
}

// E.4-happy: full chain with verifier-identity at all three links → SELECT 1.
func TestE4PooledHappyPath(t *testing.T) {
	verifier, err := fixtures.NewSCRAMVerifier("contractpass", nil)
	if err != nil {
		t.Fatal(err)
	}
	h := setupPooled(t, map[string]controlplane.EndpointFixture{
		"ep-pooled": {Roles: map[string]string{"ctrole": verifier}, Address: "127.0.0.1:" + pgbPort},
	}, userlistLine("ctrole", verifier), "")
	createRole(t, verifier)

	// клиент шлёт -pooler-суффикс (§5-роутинг): прокси передаёт raw endpointish в CP, стаб стрипает
	// суффикс (drift-tripwire — ревью 1.5-F8: смена normalize-семантики апстрима всплывёт здесь)
	out, err := h.psql("ep-pooled-pooler", "contractpass")
	if err != nil || strings.TrimSpace(out) != "1" {
		plogs, _ := run(t, "docker", "logs", h.proxyName)
		blogs, _ := run(t, "docker", "logs", ctPgb)
		t.Fatalf("pooled SELECT 1 (-pooler suffix): err=%v out=%q\nproxy:\n%s\npgbouncer:\n%s", err, out, plogs, blogs)
	}
	if h.wakeCalls.Load() == 0 {
		t.Fatal("wake не вызван — цепочка не дошла до wake_compute")
	}
}

// neg-1: auth_file == proxy cache, but pg_authid DIVERGES (different salt). Proxy→PgBouncer SCRAM
// succeeds; pass-through to PG must fail at the BACKEND login — the verifier-identity invariant's
// core (§5): agreement upstream of compute is not enough.
func TestE4PooledBackendVerifierDivergence(t *testing.T) {
	clientV, _ := fixtures.NewSCRAMVerifier("contractpass", nil)
	backendV, _ := fixtures.NewSCRAMVerifier("contractpass", []byte("a-different-16-salt")) // другая соль
	if clientV == backendV {
		t.Fatal("соли совпали — тест не дискриминирует")
	}
	h := setupPooled(t, map[string]controlplane.EndpointFixture{
		"ep-div": {Roles: map[string]string{"ctrole": clientV}, Address: "127.0.0.1:" + pgbPort},
	}, userlistLine("ctrole", clientV), "")
	createRole(t, backendV) // pg_authid несёт ДРУГОЙ верификатор

	out, err := h.psql("ep-div", "contractpass")
	if err == nil && strings.TrimSpace(out) == "1" {
		t.Fatalf("pass-through прошёл при auth_file≠pg_authid — verifier-identity-инвариант нарушен, got %q", out)
	}
	// дискриминирующий оракул: сломалось ИМЕННО на бэкенд-логине pgbouncer→PG
	blogs, _ := run(t, "docker", "logs", ctPgb)
	// «server login failed» — однозначный БЭКЕНД-маркер pgbouncer 1.24.1 (клиентский отказ логирует
	// «SASL authentication failed» без него) — ревью 1.5-F1: OR-оракул ловил и клиентский класс.
	if !strings.Contains(blogs, "server login failed") {
		t.Fatalf("ожидался отказ ИМЕННО бэкенд-логина (server login failed) в логе pgbouncer:\n%s", blogs)
	}
}

// neg-2: proxy cache (stub) == verifier A, but auth_file == verifier B. The client authenticates
// to the proxy against A; the proxy then presents A-derived keys to PgBouncer, which expects B →
// must fail at the proxy→PgBouncer hop.
func TestE4PooledProxyToPoolerDivergence(t *testing.T) {
	verA, _ := fixtures.NewSCRAMVerifier("contractpass", nil)
	verB, _ := fixtures.NewSCRAMVerifier("contractpass", []byte("b-different-16-sl"))
	h := setupPooled(t, map[string]controlplane.EndpointFixture{
		"ep-pp": {Roles: map[string]string{"ctrole": verA}, Address: "127.0.0.1:" + pgbPort},
	}, userlistLine("ctrole", verB), "")
	createRole(t, verA)

	out, err := h.psql("ep-pp", "contractpass")
	if err == nil && strings.TrimSpace(out) == "1" {
		t.Fatalf("pass-through прошёл при cache≠auth_file, got %q", out)
	}
}

// neg-3: forced user in [databases] (issue #1461) disables SCRAM pass-through.
func TestE4PooledForcedUserBreaks(t *testing.T) {
	verifier, _ := fixtures.NewSCRAMVerifier("contractpass", nil)
	forcedV, _ := fixtures.NewSCRAMVerifier("forcedpass", nil)
	h := setupPooled(t, map[string]controlplane.EndpointFixture{
		"ep-forced": {Roles: map[string]string{"ctrole": verifier}, Address: "127.0.0.1:" + pgbPort},
	}, userlistLine("ctrole", verifier)+userlistLine("forceduser", forcedV), "forceduser")
	createRole(t, verifier)
	// forceduser СУЩЕСТВУЕТ с валидным верификатором (ревью 1.5-F3: несуществующая роль давала бы
	// «missing role»-артефакт, а не механизм #1461) — отказ обязан быть структурным: захваченные
	// SCRAM-ключи привязаны к аутентифицированному пользователю, переиспользовать под forceduser нельзя.
	if out, err := run(t, "docker", "exec", ctPG, "psql", "-U", "postgres", "-c",
		fmt.Sprintf("CREATE ROLE forceduser LOGIN PASSWORD '%s'", forcedV)); err != nil {
		t.Fatalf("create forceduser: %v\n%s", err, out)
	}

	out, err := h.psql("ep-forced", "contractpass")
	if err == nil && strings.TrimSpace(out) == "1" {
		t.Fatalf("forced user не сломал pass-through (#1461), got %q", out)
	}
	blogs, _ := run(t, "docker", "logs", ctPgb)
	if !strings.Contains(blogs, "wrong password type") && !strings.Contains(blogs, "cannot do SCRAM authentication") {
		t.Fatalf("ожидался структурный отказ #1461 (wrong password type / cannot do SCRAM), лог pgbouncer:\n%s", blogs)
	}
}

// neg-4: backend role is md5 (non-SCRAM) — pass-through must break: the proxy/pooler hold SCRAM
// keys, the backend offers md5, the captured material cannot satisfy it. §5 «вход по SCRAM» on the
// compute link.
func TestE4PooledNonScramBackendBreaks(t *testing.T) {
	verifier, _ := fixtures.NewSCRAMVerifier("contractpass", nil)
	h := setupPooled(t, map[string]controlplane.EndpointFixture{
		"ep-md5": {Roles: map[string]string{"ctrole": verifier}, Address: "127.0.0.1:" + pgbPort},
	}, userlistLine("ctrole", verifier), "")
	// бэкенд-роль с md5-верификатором И per-role md5-hba (ревью 1.5-F2: при глобальном scram-hba
	// PG никогда не ПРЕДЛАГАЕТ md5 — тест вырождался в hba-артефакт, зелёный даже при сломанной фиче)
	if out, err := run(t, "docker", "exec", ctPG, "psql", "-U", "postgres", "-c",
		"SET password_encryption='md5'; CREATE ROLE ctrole LOGIN PASSWORD 'contractpass'"); err != nil {
		t.Fatalf("create md5 role: %v\n%s", err, out)
	}
	if out, err := run(t, "docker", "exec", ctPG, "bash", "-c",
		`sed -i '1i host postgres ctrole all md5' /var/lib/postgresql/data/pg_hba.conf`); err != nil {
		t.Fatalf("hba md5 line: %v\n%s", err, out)
	}
	if out, err := run(t, "docker", "exec", ctPG, "psql", "-U", "postgres", "-tAc",
		"SELECT pg_reload_conf()"); err != nil {
		t.Fatalf("reload hba: %v\n%s", err, out)
	}

	// позитивный контроль (дискриминация): обычный клиент с plaintext-паролем проходит md5-путь —
	// значит, md5 реально ПРЕДЛОЖЕН (hba-строка живая), и провал ниже — именно неспособность
	// pass-through (SCRAM-ключи без plaintext) ответить на md5, а не сломанная роль/hba.
	ctl, err := run(t, "docker", "run", "--rm", "--network", "host", "--entrypoint",
		"/usr/local/bin/psql", h.computeImg,
		fmt.Sprintf("host=127.0.0.1 port=%s user=ctrole dbname=postgres password=contractpass sslmode=disable", pgPort),
		"-tAc", "SELECT 1")
	if err != nil || strings.TrimSpace(ctl) != "1" {
		t.Fatalf("контроль: прямой md5-логин не прошёл (hba/роль сломаны — тест не дискриминирует): %v %q", err, ctl)
	}

	out, err := h.psql("ep-md5", "contractpass")
	if err == nil && strings.TrimSpace(out) == "1" {
		t.Fatalf("non-SCRAM бэкенд не сломал pass-through, got %q", out)
	}
	// наблюдённый класс 1.24.1: пулер пытается ответить на md5-запрос материалом SCRAM-ключей и
	// получает бэкенд-FATAL (не структурный клиентский отказ) — фиксируем фактический маркер
	blogs, _ := run(t, "docker", "logs", ctPgb)
	if !strings.Contains(blogs, "server login failed") {
		t.Fatalf("ожидался бэкенд-отказ (server login failed) при md5-предложении, лог:\n%s", blogs)
	}
}

// shared-verifier routing smoke (НЕ полная §4.1-семантика наследования — она в 3.2): два endpoint'а
// с одним верификатором через пулер. NB: в §5-топологии у каждого endpoint'а СВОЙ инстанс пулера —
// общий тут лишь упрощение харнесса (ревью 1.5-F9).
func TestE4PooledRoleInheritance(t *testing.T) {
	verifier, _ := fixtures.NewSCRAMVerifier("contractpass", nil)
	h := setupPooled(t, map[string]controlplane.EndpointFixture{
		"ep-parent": {Roles: map[string]string{"ctrole": verifier}, Address: "127.0.0.1:" + pgbPort},
		"ep-child":  {Roles: map[string]string{"ctrole": verifier}, Address: "127.0.0.1:" + pgbPort},
	}, userlistLine("ctrole", verifier), "")
	createRole(t, verifier)

	for _, ep := range []string{"ep-parent", "ep-child"} {
		out, err := h.psql(ep, "contractpass")
		if err != nil || strings.TrimSpace(out) != "1" {
			t.Fatalf("%s: единый верификатор не прошёл через пулер: err=%v out=%q", ep, err, out)
		}
	}
}

// rotation via API: regen auth_file (add a freshly-rotated role) + RELOAD; the new credential works
// through the pooler, AND an in-flight server connection opened before the RELOAD survives it
// (transaction pool; #1157 — no TLS recycle on auth_file-only change). Mirrors the §5 rotation path
// (invalidate proxy cache + regen auth_file + RELOAD → reconfigure; existing server-conns live).
func TestE4PooledRotationAPI(t *testing.T) {
	v1, _ := fixtures.NewSCRAMVerifier("contractpass", nil)
	h := setupPooled(t, map[string]controlplane.EndpointFixture{
		"ep-rot": {Roles: map[string]string{"ctrole": v1}, Address: "127.0.0.1:" + pgbPort},
	}, userlistLine("ctrole", v1), "")
	createRole(t, v1)

	// прогрев happy-пути
	if out, err := h.psql("ep-rot", "contractpass"); err != nil || strings.TrimSpace(out) != "1" {
		t.Fatalf("прогрев: %v %q", err, out)
	}

	// in-flight соединение, занявшее server-коннект, должно пережить RELOAD
	sleepDone := make(chan error, 1)
	go func() {
		_, err := run(t, "docker", "run", "--rm", "--network", "host", "--entrypoint",
			"/usr/local/bin/psql", h.computeImg,
			fmt.Sprintf("host=127.0.0.1 port=%s user=ctrole dbname=postgres password=contractpass options=endpoint=ep-rot sslmode=disable", proxyPort),
			"-tAc", "SELECT pg_sleep(8), 'survived'")
		sleepDone <- err
	}()
	// ревью 1.5-F5: слепой sleep делал «дожитие» вакуозным при медленном старте контейнера —
	// ждём, пока server-коннект in-flight клиента реально виден пулеру
	waitFor(t, "in-flight server conn", 6*time.Second, func() bool {
		out, err := h.pgbAdmin("SHOW SERVERS")
		return err == nil && strings.Contains(out, "active")
	})

	// НАСТОЯЩАЯ same-role ротация (ревью 1.5-F4): НОВЫЙ верификатор ctrole в pg_authid + перегенерация
	// userlist (bind-mount даёт контейнеру видеть файл) + RELOAD. Прокси-кэш НЕ инвалидируется — это
	// измеряемая часть §5 («инвалидация кэша прокси» обязательна — демонстрируем её необходимость).
	v2, _ := fixtures.NewSCRAMVerifier("rotatedpass", nil)
	if out, err := run(t, "docker", "exec", ctPG, "psql", "-U", "postgres", "-c",
		fmt.Sprintf("ALTER ROLE ctrole PASSWORD '%s'", v2)); err != nil {
		t.Fatalf("rotate role: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(h.cfgDir, "userlist.txt"), []byte(userlistLine("ctrole", v2)), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := h.pgbAdmin("RELOAD"); err != nil {
		t.Fatalf("RELOAD: %v %q", err, out)
	}

	// in-flight соединение пережило RELOAD (auth_file-only change не рециклит; non-TLS — #1157-TLS-кейс
	// в 5.x): транзакция стартовала ДО ротации и обязана дожить
	if err := <-sleepDone; err != nil {
		t.Fatalf("in-flight server-соединение не пережило RELOAD: %v", err)
	}

	// ревокация: СТАРЫЙ пароль больше не проходит через пулер (изменённая запись подхвачена RELOAD)
	out, err := run(t, "docker", "run", "--rm", "--network", "host", "--entrypoint",
		"/usr/local/bin/psql", h.computeImg,
		fmt.Sprintf("host=127.0.0.1 port=%s user=ctrole dbname=postgres password=contractpass sslmode=disable", pgbPort),
		"-tAc", "SELECT 1")
	if err == nil && strings.TrimSpace(out) == "1" {
		t.Fatalf("старый пароль прошёл после ротации+RELOAD — ревокация не сработала")
	}
	// новый пароль работает напрямую через пулер (RELOAD подхватил ИЗМЕНЁННУЮ запись)
	out, err = run(t, "docker", "run", "--rm", "--network", "host", "--entrypoint",
		"/usr/local/bin/psql", h.computeImg,
		fmt.Sprintf("host=127.0.0.1 port=%s user=ctrole dbname=postgres password=rotatedpass sslmode=disable", pgbPort),
		"-tAc", "SELECT 1")
	if err != nil || strings.TrimSpace(out) != "1" {
		t.Fatalf("новый пароль не прошёл через пулер после RELOAD: %v %q", err, out)
	}

	// §5-инвалидация, измеренный факт: прокси-кэш ещё несёт СТАРЫЙ верификатор ⇒
	// (а) новый пароль через прокси ОТКЛОНЯЕТСЯ (клиентская аутентификация против старого кэша);
	// (б) старый пароль через прокси проходит клиентский хоп, но ключи от старого верификатора
	// бьются о новый userlist/pg_authid ⇒ цепочка падает. Оба факта = «инвалидация кэша обязательна».
	if out, err := h.psql("ep-rot", "rotatedpass"); err == nil && strings.TrimSpace(out) == "1" {
		t.Fatalf("новый пароль прошёл через прокси БЕЗ инвалидации кэша — кэш не работает? %q", out)
	}
	if out, err := h.psql("ep-rot", "contractpass"); err == nil && strings.TrimSpace(out) == "1" {
		t.Fatalf("старый пароль дал SELECT 1 после ротации бэкенда — pass-through сломан? %q", out)
	}
}

// channel-binding behavioral fact on the pooled front WITHOUT proxy TLS: a direct SCRAM client to
// PgBouncer with channel_binding=require has no TLS channel → must be refused. (Full
// client→TLS-proxy→pooled channel-binding path needs a proxy TLS front — deferred, see plan.)
func TestE4PooledChannelBindingRequireNoTLS(t *testing.T) {
	verifier, _ := fixtures.NewSCRAMVerifier("contractpass", nil)
	h := setupPooled(t, map[string]controlplane.EndpointFixture{
		"ep-cb": {Roles: map[string]string{"ctrole": verifier}, Address: "127.0.0.1:" + pgbPort},
	}, userlistLine("ctrole", verifier), "")
	createRole(t, verifier)

	out, err := run(t, "docker", "run", "--rm", "--network", "host", "--entrypoint",
		"/usr/local/bin/psql", h.computeImg,
		fmt.Sprintf("host=127.0.0.1 port=%s user=ctrole dbname=postgres password=contractpass channel_binding=require sslmode=disable", pgbPort),
		"-tAc", "SELECT 1")
	if err == nil && strings.TrimSpace(out) == "1" {
		t.Fatalf("channel_binding=require без TLS на pooled-фронте прошёл — неожиданно: %q", out)
	}
	t.Logf("channel_binding=require без TLS отклонён (ожидаемо): %s", strings.TrimSpace(out))
}

// channel-binding fact #2 (ревью 1.5-F6): PgBouncer 1.24.1 С TLS-фронтом — предлагает ли он
// SCRAM-PLUS? Клиент с channel_binding=require по TLS: если пулер не анонсирует SCRAM-SHA-256-PLUS,
// libpq падает с «does not support channel binding»-классом (НЕ «SSL not in use») — это и есть
// поведенческий факт pooled-фронта, который Прил. F адресует D.11.
func TestE4PooledChannelBindingTLSNoScramPlus(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker недоступен")
	}
	pooledCleanup(t)
	t.Cleanup(func() { pooledCleanup(t) })
	computeImg := img("E2E_COMPUTE_IMAGE_V17", "localhost:5000/neon-compute-node-v17:8f60b04")
	startPG(t)
	verifier, _ := fixtures.NewSCRAMVerifier("contractpass", nil)
	createRole(t, verifier)

	dir := t.TempDir()
	if out, err := run(t, "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
		"-keyout", filepath.Join(dir, "tls.key"), "-out", filepath.Join(dir, "tls.crt"),
		"-days", "1", "-subj", "/CN=pgbouncer-test"); err != nil {
		t.Skipf("openssl недоступен: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "userlist.txt"), []byte(userlistLine("ctrole", verifier)), 0o644); err != nil {
		t.Fatal(err)
	}
	ini := fmt.Sprintf(`[databases]
postgres = host=127.0.0.1 port=%s dbname=postgres
[pgbouncer]
listen_addr = 127.0.0.1
listen_port = %s
unix_socket_dir =
auth_type = scram-sha-256
auth_file = /cfg/userlist.txt
pool_mode = transaction
client_tls_sslmode = allow
client_tls_cert_file = /cfg/tls.crt
client_tls_key_file = /cfg/tls.key
`, pgPort, pgbPort)
	if err := os.WriteFile(filepath.Join(dir, "pgbouncer.ini"), []byte(ini), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"tls.key", "tls.crt"} {
		_ = os.Chmod(filepath.Join(dir, f), 0o644) // тестовый серт; pgbouncer не энфорсит права ключа
	}
	_ = os.Chmod(dir, 0o755)
	if out, err := run(t, "docker", "run", "-d", "--name", ctPgb, "--network", "host",
		"-v", dir+":/cfg:ro", "--entrypoint", "/usr/local/bin/pgbouncer", computeImg,
		"/cfg/pgbouncer.ini"); err != nil {
		t.Fatalf("pgbouncer-tls start: %v\n%s", err, out)
	}
	waitFor(t, "pgbouncer-tls", 30*time.Second, func() bool {
		out, err := run(t, "docker", "logs", ctPgb)
		return err == nil && strings.Contains(out, "listening on")
	})

	out, err := run(t, "docker", "run", "--rm", "--network", "host", "--entrypoint",
		"/usr/local/bin/psql", computeImg,
		fmt.Sprintf("host=127.0.0.1 port=%s user=ctrole dbname=postgres password=contractpass sslmode=require channel_binding=require", pgbPort),
		"-tAc", "SELECT 1")
	if err == nil && strings.TrimSpace(out) == "1" {
		t.Logf("НЕОЖИДАННО: pgbouncer 1.24.1 поддержал channel binding (SCRAM-PLUS) — фиксируем как факт")
		return
	}
	low := strings.ToLower(out)
	if !strings.Contains(low, "channel binding") {
		t.Fatalf("отказ не про channel binding (класс ошибки не дискриминирует): %q", out)
	}
	if strings.Contains(low, "ssl not in use") {
		t.Fatalf("TLS не поднялся — тест выродился в no-SSL-кейс: %q", out)
	}
	t.Logf("факт: pgbouncer 1.24.1 с TLS-фронтом НЕ предлагает SCRAM-PLUS: %s", strings.TrimSpace(out))
}
