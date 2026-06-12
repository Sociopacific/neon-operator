// 1.4/D.6 — поллер админ-консолей флота PgBouncer: свип SHOW POOLS по N unix-сокетам с заданным
// интервалом; метрики — длительность свипа, ошибки, CPU самого поллера (rusage).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

func main() {
	var (
		work     = flag.String("work", "/tmp/pgb-fleet", "каталог флота")
		n        = flag.Int("n", 1000, "число инстансов")
		interval = flag.Duration("interval", time.Second, "интервал свипа")
		sweeps   = flag.Int("sweeps", 30, "число свипов")
		conc     = flag.Int("conc", 64, "параллельность опроса")
		out      = flag.String("out", "", "json-файл результата")
		persist  = flag.Bool("persistent", false, "держать admin-коннекты между свипами (агентская схема)")
	)
	flag.Parse()
	pass := os.Getenv("PGPASSWORD")

	var durations []float64
	var errsTotal int64
	ctx := context.Background()
	var conns []*pgx.Conn
	if *persist { // агентская схема: один admin-коннект на инстанс, scram платится один раз
		for i := 1; i <= *n; i++ {
			dsn := fmt.Sprintf("host=%s/i%d port=6432 user=app password=%s dbname=pgbouncer default_query_exec_mode=simple_protocol", *work, i, pass)
			c, err := pgx.Connect(ctx, dsn)
			if err != nil {
				log.Fatalf("persistent connect i%d: %v", i, err)
			}
			conns = append(conns, c)
		}
		log.Printf("persistent: %d admin-коннектов установлено", len(conns))
	}
	tick := time.NewTicker(*interval)
	defer tick.Stop()
	var ru0 syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru0)
	t0 := time.Now()

	for s := 0; s < *sweeps; s++ {
		<-tick.C
		st := time.Now()
		sem := make(chan struct{}, *conc)
		var wg sync.WaitGroup
		var mu sync.Mutex
		errs := 0
		for i := 1; i <= *n; i++ {
			wg.Add(1)
			sem <- struct{}{}
			go func(i int) {
				defer wg.Done()
				defer func() { <-sem }()
				cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				var conn *pgx.Conn
				if *persist {
					conn = conns[i-1]
				} else {
					dsn := fmt.Sprintf("host=%s/i%d port=6432 user=app password=%s dbname=pgbouncer default_query_exec_mode=simple_protocol", *work, i, pass)
					var err error
					conn, err = pgx.Connect(cctx, dsn)
					if err != nil {
						mu.Lock()
						errs++
						mu.Unlock()
						return
					}
					defer conn.Close(context.Background())
				}
				rows, err := conn.Query(cctx, "SHOW POOLS")
				if err == nil {
					for rows.Next() {
					}
					rows.Close()
				}
				if err != nil {
					mu.Lock()
					errs++
					mu.Unlock()
				}
			}(i)
		}
		wg.Wait()
		d := time.Since(st).Seconds() * 1000
		durations = append(durations, d)
		errsTotal += int64(errs)
		if s%10 == 0 {
			log.Printf("свип %d/%d: %.0f мс, ошибок %d", s+1, *sweeps, d, errs)
		}
	}
	var ru1 syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru1)
	wall := time.Since(t0).Seconds()
	cpu := float64(ru1.Utime.Nano()-ru0.Utime.Nano()+ru1.Stime.Nano()-ru0.Stime.Nano()) / 1e9

	sort.Float64s(durations)
	res := map[string]any{
		"n": *n, "interval": interval.String(), "sweeps": *sweeps,
		"sweep_p50_ms": durations[len(durations)/2],
		"sweep_p99_ms": durations[int(float64(len(durations))*0.99)],
		"sweep_max_ms": durations[len(durations)-1],
		"errors_total": errsTotal,
		"poller_cpu_s": cpu, "wall_s": wall, "poller_cpu_pct": cpu / wall * 100,
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))
	if *out != "" {
		_ = os.WriteFile(*out, b, 0o644)
	}
}
