// 1.1/D.12 — синтетический генератор классов нагрузки CP-БД по модели RFC v1.16 §4.4.
// Open-loop пуассоновские приходы на класс (без coordinated omission), HDR-гистограммы p50/p99/p999,
// таймлайн снапшотов CSV (тик 5 с) для корреляции с внешними событиями (partition detach/drop).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	hdr "github.com/HdrHistogram/hdrhistogram-go"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	numEndpoints = 100_000 // ориентир §4.4 (10⁵ total)
	activeSet    = 20_000  // 2×10⁴ одновременно активных
	numShards    = 256     // K (§4.3)
	numReplicas  = 4       // N синтетических gate-реплик
	gateClassID  = 4242    // classid advisory-локов gate (§4.3)
)

// ---------- статистика ----------

type classStats struct {
	name     string
	mu       sync.Mutex
	interval *hdr.Histogram // сбрасывается каждым снапшотом
	total    *hdr.Histogram
	count    atomic.Int64
	errs     atomic.Int64
}

func newClassStats(name string) *classStats {
	return &classStats{
		name:     name,
		interval: hdr.New(1, 60_000_000, 3), // мкс, до 60 с
		total:    hdr.New(1, 60_000_000, 3),
	}
}

func (s *classStats) record(d time.Duration, err error) {
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return // артефакт шатдауна, не ошибка класса (ревью 1.1 F8)
		}
		if n := s.errs.Add(1); n <= 3 { // первые ошибки класса — в лог (диагностика, не шум)
			log.Printf("class %s error #%d: %v", s.name, n, err)
		}
		return
	}
	us := d.Microseconds()
	if us < 1 {
		us = 1
	}
	s.mu.Lock()
	if e := s.interval.RecordValue(us); e != nil {
		log.Printf("class %s: RecordValue(%dus): %v", s.name, us, e)
	}
	_ = s.total.RecordValue(us)
	s.mu.Unlock()
	s.count.Add(1)
}

type registry struct {
	mu      sync.Mutex
	classes map[string]*classStats
}

func (r *registry) get(name string) *classStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.classes[name]; ok {
		return s
	}
	s := newClassStats(name)
	r.classes[name] = s
	return s
}

// снапшот раз в tick: CSV-строка на класс (interval-гистограмма сбрасывается)
func (r *registry) snapshotLoop(ctx context.Context, w *os.File, tick time.Duration) {
	fmt.Fprintln(w, "ts,class,count_interval,errors_total,p50_ms,p99_ms,p999_ms,max_ms")
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			r.emit(w, time.Now()) // финальный снапшот: без него хвост последней ступени теряется (ревью r2-F2)
			return
		case now := <-t.C:
			r.emit(w, now)
		}
	}
}

func (r *registry) emit(w *os.File, now time.Time) {
	r.mu.Lock()
	names := make([]string, 0, len(r.classes))
	for n := range r.classes {
		names = append(names, n)
	}
	r.mu.Unlock()
	for _, n := range names {
		s := r.get(n)
		s.mu.Lock()
		h := s.interval
		fmt.Fprintf(w, "%s,%s,%d,%d,%.2f,%.2f,%.2f,%.2f\n",
			now.UTC().Format(time.RFC3339), n, h.TotalCount(), s.errs.Load(),
			float64(h.ValueAtQuantile(50))/1000, float64(h.ValueAtQuantile(99))/1000,
			float64(h.ValueAtQuantile(99.9))/1000, float64(h.Max())/1000)
		s.interval = hdr.New(1, 60_000_000, 3)
		s.mu.Unlock()
	}
}

type finalClass struct {
	Count  int64   `json:"count"`
	Errors int64   `json:"errors"`
	P50ms  float64 `json:"p50_ms"`
	P99ms  float64 `json:"p99_ms"`
	P999ms float64 `json:"p999_ms"`
	MaxMs  float64 `json:"max_ms"`
}

func (r *registry) finalJSON(path string, meta map[string]any) error {
	out := map[string]any{"meta": meta}
	cls := map[string]finalClass{}
	r.mu.Lock()
	defer r.mu.Unlock()
	for n, s := range r.classes {
		s.mu.Lock()
		h := s.total
		cls[n] = finalClass{
			Count: s.count.Load(), Errors: s.errs.Load(),
			P50ms:  float64(h.ValueAtQuantile(50)) / 1000,
			P99ms:  float64(h.ValueAtQuantile(99)) / 1000,
			P999ms: float64(h.ValueAtQuantile(99.9)) / 1000,
			MaxMs:  float64(h.Max()) / 1000,
		}
		s.mu.Unlock()
	}
	out["classes"] = cls
	b, _ := json.MarshalIndent(out, "", "  ")
	return os.WriteFile(path, b, 0o644)
}

// ---------- пуассоновский open-loop генератор ----------

// rateFn — целевой rate в момент t (позволяет шторм/ramp без перезапуска).
// АБСОЛЮТНОЕ расписание с catch-up (ревью 1.1 F2): диспетчерская стоимость итерации не сдвигает
// приходы — просроченные стреляют немедленно, достигнутый rate == целевому, пока хватает CPU.
func poissonLoop(ctx context.Context, rng *rand.Rand, rateFn func(elapsed time.Duration) float64, start time.Time, op func(), dispatched *atomic.Int64) {
	next := time.Now()
	for {
		rate := rateFn(time.Since(start))
		if rate <= 0 {
			next = time.Now().Add(200 * time.Millisecond)
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
			continue
		}
		next = next.Add(time.Duration(rng.ExpFloat64() / rate * float64(time.Second)))
		if d := time.Until(next); d > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(d):
			}
		} else if ctx.Err() != nil {
			return
		}
		dispatched.Add(1)
		go op() // open-loop: латентность операции не сдвигает приходы
	}
}

func constRate(r float64) func(time.Duration) float64 {
	return func(time.Duration) float64 { return r }
}

// шторм: фон + плато rate на периодах [start_i, start_i+dur]
func stormRate(base, storm float64, period, dur time.Duration) func(time.Duration) float64 {
	return func(e time.Duration) float64 {
		if period <= 0 {
			return base
		}
		if e%period < dur {
			return storm
		}
		return base
	}
}

// ступенчатый ramp: каждые stepDur rate удваивается от start
func rampRate(start float64, stepDur time.Duration, steps int) func(time.Duration) float64 {
	return func(e time.Duration) float64 {
		step := int(e / stepDur)
		if step >= steps {
			return 0 // ramp закончен
		}
		return start * math.Pow(2, float64(step))
	}
}

// ---------- классы нагрузки (§4.4) ----------

func randEndpoint(rng *rand.Rand) int64 { return int64(rng.Intn(activeSet)) + 1 } // активный набор = первые 2×10⁴

type harness struct {
	pool    *pgxpool.Pool // через PgBouncer (transaction mode)
	reg     *registry
	rngPool sync.Pool
}

func (h *harness) rng() *rand.Rand  { return h.rngPool.Get().(*rand.Rand) }
func (h *harness) put(r *rand.Rand) { h.rngPool.Put(r) }

func (h *harness) verifierRead(ctx context.Context) {
	s := h.reg.get("verifier_read")
	rng := h.rng()
	id := randEndpoint(rng)
	h.put(rng)
	t0 := time.Now()
	var v string
	err := h.pool.QueryRow(ctx, "SELECT verifier FROM role_secrets WHERE role_id = $1", id).Scan(&v)
	s.record(time.Since(t0), err)
}

func (h *harness) connectResolution(ctx context.Context) {
	s := h.reg.get("connect_resolution")
	rng := h.rng()
	id := randEndpoint(rng)
	h.put(rng)
	t0 := time.Now()
	var state, addr string
	var epoch int64
	err := h.pool.QueryRow(ctx,
		`SELECT g.state, g.epoch, coalesce(r.compute_addr,'') FROM gate_state g
		   JOIN routing_state r USING (endpoint_id) WHERE g.endpoint_id = $1`, id).
		Scan(&state, &epoch, &addr)
	s.record(time.Since(t0), err)
}

const (
	fencedSelect = "SELECT 1 FROM gate_shard_fence WHERE shard_id=$1 AND owner_id=$2 AND epoch=$3 FOR SHARE"
	gateUpdate   = "UPDATE gate_state SET state=$1, epoch=$2, updated_at=now() WHERE endpoint_id=$3 AND epoch<=$2"
)

// композитное wake-событие (ревью 1.1 F5): реальный шторм коррелирован — резолюция (miss) →
// fenced waking+job → конвейер: fenced active + routing_state UPDATE + invalidation INSERT,
// ВСЁ по одному endpoint'у (контеншн строки, как в жизни). ~12 statement'ов / 3 транзакции.
func (h *harness) wakeEvent(ctx context.Context) {
	s := h.reg.get("wake_event")
	rng := h.rng()
	id := randEndpoint(rng)
	h.put(rng)
	shard := int(id % numShards)
	owner := fmt.Sprintf("replica-%d", shard%numReplicas)
	t0 := time.Now()
	err := func() error {
		var state, addr string
		var epoch int64
		if err := h.pool.QueryRow(ctx,
			`SELECT g.state, g.epoch, coalesce(r.compute_addr,'') FROM gate_state g
			   JOIN routing_state r USING (endpoint_id) WHERE g.endpoint_id = $1`, id).
			Scan(&state, &epoch, &addr); err != nil {
			return err
		}
		if err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error { // waking + job (одна fenced-tx, §4.3)
			var one int
			if err := tx.QueryRow(ctx, fencedSelect, shard, owner, 1).Scan(&one); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, gateUpdate, "waking", 1, id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "INSERT INTO jobs (endpoint_id, epoch, action) VALUES ($1,$2,'start')", id, 1)
			return err
		}); err != nil {
			return err
		}
		return pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error { // конвейер: active + routing + инвалидация
			var one int
			if err := tx.QueryRow(ctx, fencedSelect, shard, owner, 1).Scan(&one); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, gateUpdate, "active", 1, id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx,
				"UPDATE routing_state SET compute_addr = 'compute-'||$1||'.svc:5432', updated_at = now() WHERE endpoint_id = $1", id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "INSERT INTO invalidations (kind, key) VALUES ('routing', $1)", id)
			return err
		})
	}()
	s.record(time.Since(t0), err)
}

// fenced-пара §4.3 (FOR SHARE на fence + UPDATE gate_state), половина переходов создаёт job
func (h *harness) gateFencedUpdate(ctx context.Context) {
	s := h.reg.get("gate_fenced_update")
	rng := h.rng()
	id := randEndpoint(rng)
	withJob := rng.Intn(2) == 0
	h.put(rng)
	shard := int(id % numShards)
	owner := fmt.Sprintf("replica-%d", shard%numReplicas)
	t0 := time.Now()
	err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, fencedSelect, shard, owner, 1).Scan(&one); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, gateUpdate,
			pick("waking", "active", "suspending", "suspended"), 1, id); err != nil {
			return err
		}
		if withJob {
			if _, err := tx.Exec(ctx,
				"INSERT INTO jobs (endpoint_id, epoch, action) VALUES ($1,$2,'configure')", id, 1); err != nil {
				return err
			}
		}
		return nil
	})
	s.record(time.Since(t0), err)
}

func (h *harness) outboxInsert(ctx context.Context) {
	s := h.reg.get("outbox_insert")
	rng := h.rng()
	id := int64(rng.Intn(numEndpoints)) + 1
	h.put(rng)
	t0 := time.Now()
	err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE endpoints SET updated_at=now() WHERE endpoint_id=$1", id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`INSERT INTO operations (endpoint_id, kind, payload) VALUES ($1,'branch_create','{"src":"api"}')`, id)
		return err
	})
	s.record(time.Since(t0), err)
}

func (h *harness) auditInsert(ctx context.Context) {
	s := h.reg.get("audit_insert")
	t0 := time.Now()
	_, err := h.pool.Exec(ctx,
		`INSERT INTO audit (principal, action, details) VALUES ('api-key-1','endpoint.update','{}')`)
	s.record(time.Since(t0), err)
}

func (h *harness) pollInvalidation(ctx context.Context, cursor *atomic.Int64) {
	s := h.reg.get("poll_invalidation")
	t0 := time.Now()
	rows, err := h.pool.Query(ctx,
		"SELECT inval_id FROM invalidations WHERE inval_id > $1 ORDER BY inval_id LIMIT 100", cursor.Load())
	if err == nil {
		var last int64
		for rows.Next() {
			_ = rows.Scan(&last)
		}
		rows.Close()
		err = rows.Err()
		if last > 0 {
			cursor.Store(last)
		}
	}
	s.record(time.Since(t0), err)
}

// SKIP LOCKED-воркер job-очереди (закрытый цикл с тиком — модель compute-config §4.3)
func (h *harness) jobPollWorker(ctx context.Context, tick time.Duration) {
	s := h.reg.get("job_poll")
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			t0 := time.Now()
			err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
				rows, err := tx.Query(ctx,
					`SELECT job_id FROM jobs WHERE state='pending' ORDER BY job_id FOR UPDATE SKIP LOCKED LIMIT 10`)
				if err != nil {
					return err
				}
				var ids []int64
				for rows.Next() {
					var id int64
					if err := rows.Scan(&id); err != nil {
						rows.Close()
						return err
					}
					ids = append(ids, id)
				}
				rows.Close()
				if err := rows.Err(); err != nil {
					return err
				}
				if len(ids) > 0 {
					_, err = tx.Exec(ctx, "UPDATE jobs SET state='done' WHERE job_id = ANY($1)", ids)
				}
				return err
			})
			s.record(time.Since(t0), err)
		}
	}
}

// gate-реплика: 1 выделенное session-соединение МИМО пулера, K/N advisory-локов,
// батч-heartbeat раз в 2 с (§4.3); недобор строк = потеря шардов — фиксируется как ошибка
func (h *harness) gateReplica(ctx context.Context, directDSN string, replica int, wg *sync.WaitGroup) {
	defer wg.Done()
	s := h.reg.get("heartbeat")
	conn, err := pgx.Connect(ctx, directDSN)
	if err != nil {
		log.Printf("gate replica %d: connect: %v", replica, err)
		s.errs.Add(1)
		return
	}
	defer conn.Close(context.Background())
	owner := fmt.Sprintf("replica-%d", replica)
	var shards []int32
	for sh := 0; sh < numShards; sh++ {
		if sh%numReplicas == replica {
			shards = append(shards, int32(sh))
			if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1,$2)", gateClassID, sh); err != nil {
				log.Printf("gate replica %d: advisory_lock(%d): %v", replica, sh, err)
				s.errs.Add(1)
				return
			}
		}
	}
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			t0 := time.Now()
			tag, err := conn.Exec(ctx,
				`UPDATE gate_shard_lease SET heartbeat_seq = heartbeat_seq + 1,
				        expires_at = now() + interval '6 seconds'
				  WHERE shard_id = ANY($1) AND owner_id = $2`, shards, owner)
			if err == nil && tag.RowsAffected() != int64(len(shards)) {
				err = fmt.Errorf("lost shards: heartbeat hit %d of %d", tag.RowsAffected(), len(shards))
			}
			s.record(time.Since(t0), err)
		}
	}
}

var rngMu sync.Mutex
var sharedRng = rand.New(rand.NewSource(42))

func pick(opts ...string) string {
	rngMu.Lock()
	defer rngMu.Unlock()
	return opts[sharedRng.Intn(len(opts))]
}

// ---------- seed ----------

func seed(ctx context.Context, dsn string) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	steps := []string{
		fmt.Sprintf(`INSERT INTO endpoints SELECT i, i/10+1, 'ep-'||i, now() FROM generate_series(1,%d) i`, numEndpoints),
		fmt.Sprintf(`INSERT INTO role_secrets SELECT i, i, 'SCRAM-SHA-256$4096:c2FsdHNhbHRzYWx0c2FsdA==$'||md5(i::text)||':'||md5((i+1)::text), now() FROM generate_series(1,%d) i`, numEndpoints),
		fmt.Sprintf(`INSERT INTO gate_state SELECT i, i %% %d, 'suspended', 1, now() FROM generate_series(1,%d) i`, numShards, numEndpoints),
		fmt.Sprintf(`INSERT INTO routing_state SELECT i, 'compute-'||i||'.svc:5432', now() FROM generate_series(1,%d) i`, numEndpoints),
		fmt.Sprintf(`INSERT INTO gate_shard_lease SELECT s, 'replica-'||(s %% %d), 1, 0, now()+interval '6 seconds' FROM generate_series(0,%d) s`, numReplicas, numShards-1),
		fmt.Sprintf(`INSERT INTO gate_shard_fence SELECT s, 'replica-'||(s %% %d), 1 FROM generate_series(0,%d) s`, numReplicas, numShards-1),
		`INSERT INTO invalidations (kind, key) SELECT 'project_info', i FROM generate_series(1,1000) i`,
	}
	// партиции: 3 старых месяца (с данными — drop должен быть нетривиален), текущий, следующий
	for m := -3; m <= 1; m++ {
		for _, tbl := range []string{"operations", "audit"} {
			steps = append(steps, fmt.Sprintf(
				`CREATE TABLE %s_m%s PARTITION OF %s FOR VALUES FROM (date_trunc('month', now()) + interval '%d months') TO (date_trunc('month', now()) + interval '%d months')`,
				tbl, monthSuffix(m), tbl, m, m+1))
		}
	}
	for m := -3; m <= -1; m++ {
		steps = append(steps, fmt.Sprintf(
			`INSERT INTO operations (endpoint_id, kind, status, payload, created_at)
			 SELECT i %% %d + 1, 'op', 'finished', '{}', date_trunc('month', now()) + interval '%d months' + (i %% 28) * interval '1 day'
			 FROM generate_series(1,200000) i`, numEndpoints, m))
		steps = append(steps, fmt.Sprintf(
			`INSERT INTO audit (principal, action, details, created_at)
			 SELECT 'key-'||(i %% 50), 'act', '{}', date_trunc('month', now()) + interval '%d months' + (i %% 28) * interval '1 day'
			 FROM generate_series(1,100000) i`, m))
	}
	steps = append(steps, "VACUUM ANALYZE")
	for i, s := range steps {
		t0 := time.Now()
		if _, err := conn.Exec(ctx, s); err != nil {
			return fmt.Errorf("seed step %d: %w", i, err)
		}
		log.Printf("seed step %d/%d ok (%.1fs)", i+1, len(steps), time.Since(t0).Seconds())
	}
	return nil
}

func monthSuffix(m int) string {
	if m < 0 {
		return fmt.Sprintf("minus%d", -m)
	}
	return fmt.Sprintf("plus%d", m)
}

// ---------- main ----------

func main() {
	var (
		mode      = flag.String("mode", "mix", "seed | mix | storm | ramp")
		dsn       = flag.String("dsn", "", "DSN через PgBouncer (transaction mode)")
		directDSN = flag.String("direct-dsn", "", "прямой DSN (session-соединения gate)")
		duration  = flag.Duration("duration", 10*time.Minute, "длительность прогона")
		outDir    = flag.String("out", "out", "каталог результатов")
		label     = flag.String("label", "", "метка прогона (имена файлов)")
	)
	flag.Parse()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if *mode == "seed" {
		if err := seed(ctx, *directDSN); err != nil {
			log.Fatalf("seed: %v", err)
		}
		log.Println("seed done")
		return
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		log.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(*dsn)
	if err != nil {
		log.Fatal(err)
	}
	cfg.MaxConns = 400 // сотни клиентских соединений — демонстрация connection-бюджета
	cfg.MinConns = 200
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	h := &harness{pool: pool, reg: &registry{classes: map[string]*classStats{}},
		rngPool: sync.Pool{New: func() any { return rand.New(rand.NewSource(time.Now().UnixNano())) }}}

	csvf, err := os.Create(filepath.Join(*outDir, *label+"-timeline.csv"))
	if err != nil {
		log.Fatal(err)
	}
	defer csvf.Close()
	go h.reg.snapshotLoop(ctx, csvf, 5*time.Second)

	var wg sync.WaitGroup
	// gate-реплики: session-соединения мимо пулера + heartbeat (во всех режимах)
	for r := 0; r < numReplicas; r++ {
		wg.Add(1)
		go h.gateReplica(ctx, *directDSN, r, &wg)
	}
	// SKIP LOCKED-воркеры
	for w := 0; w < 5; w++ {
		go h.jobPollWorker(ctx, 100*time.Millisecond)
	}
	var cursor atomic.Int64
	start := time.Now()

	type cls struct {
		name string
		rate func(time.Duration) float64
		op   func()
	}
	baseMix := []cls{
		{"verifier_read", constRate(330), func() { h.verifierRead(ctx) }},
		{"outbox_insert", constRate(30), func() { h.outboxInsert(ctx) }},
		{"audit_insert", constRate(20), func() { h.auditInsert(ctx) }},
		{"poll_invalidation", constRate(5), func() { h.pollInvalidation(ctx, &cursor) }},
	}
	switch *mode {
	case "mix": // сценарий A/D/E: фоновые rates модели §4.4
		baseMix = append(baseMix,
			cls{"connect_resolution", constRate(200), func() { h.connectResolution(ctx) }},
			cls{"gate_fenced_update", constRate(20), func() { h.gateFencedUpdate(ctx) }})
	case "storm": // сценарий B: КОРРЕЛИРОВАННЫЙ шторм (ревью F5) — композитные wake-события
		// 100 wake/с (≈200 fenced-tx/с + routing/invalidation) плато 60 с каждые 120 с
		baseMix = append(baseMix,
			cls{"connect_resolution", constRate(200), func() { h.connectResolution(ctx) }},
			cls{"gate_fenced_update", constRate(20), func() { h.gateFencedUpdate(ctx) }},
			cls{"wake_event", stormRate(0, 100, 120*time.Second, 60*time.Second), func() { h.wakeEvent(ctx) }})
	case "ramp": // сценарий C: верхняя оценка класса connect-резолюций, 200→3200/с
		baseMix = append(baseMix,
			cls{"connect_resolution", rampRate(200, 60*time.Second, 5), func() { h.connectResolution(ctx) }},
			cls{"gate_fenced_update", constRate(20), func() { h.gateFencedUpdate(ctx) }})
	default:
		log.Fatalf("unknown mode %q", *mode)
	}
	dispatched := map[string]*atomic.Int64{}
	for i, c := range baseMix {
		c := c
		d := &atomic.Int64{}
		dispatched[c.name] = d
		go poissonLoop(ctx, rand.New(rand.NewSource(int64(i+1))), c.rate, start, c.op, d)
	}

	log.Printf("running mode=%s for %s", *mode, *duration)
	time.Sleep(*duration)
	cancel()
	wg.Wait()
	disp := map[string]int64{}
	for n, d := range dispatched {
		disp[n] = d.Load() // достигнутый диспатч — сверка с целевым rate (ревью F2)
	}
	final := filepath.Join(*outDir, *label+"-final.json")
	if err := h.reg.finalJSON(final, map[string]any{
		"mode": *mode, "duration": duration.String(), "started": start.UTC().Format(time.RFC3339),
		"endpoints": numEndpoints, "active_set": activeSet, "shards": numShards, "replicas": numReplicas,
		"dispatched": disp,
	}); err != nil {
		log.Fatal(err)
	}
	log.Printf("final stats: %s", final)
}
