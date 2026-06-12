// 1.3/D.4 — stall-детектор миграции шарда: два ПЕРСИСТЕНТНЫХ соединения (чтения, форсирующие
// getpage→pageserver, и записи), латентность каждой операции с таймстемпом → CSV. Разрыв
// соединения классифицируется (server FATAL vs io/port-forward) — критерий SLO «без разрыва».
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	hdr "github.com/HdrHistogram/hdrhistogram-go"
	"github.com/jackc/pgx/v5"
)

type stream struct {
	name       string
	hist       *hdr.Histogram
	mu         sync.Mutex
	errsIO     atomic.Int64
	errsFatal  atomic.Int64
	reconnects atomic.Int64
	ops        atomic.Int64
}

func classify(err error) string {
	s := err.Error()
	if strings.Contains(s, "FATAL") || strings.Contains(s, "57P01") || strings.Contains(s, "административн") {
		return "fatal"
	}
	return "io"
}

// цикл одного потока: персистентное соединение, реконнект только после зафиксированной ошибки
func runStream(ctx context.Context, st *stream, dsn, query string, tick time.Duration, w *bufio.Writer, wmu *sync.Mutex, args func() []any) {
	var conn *pgx.Conn
	connect := func() {
		for ctx.Err() == nil {
			c, err := pgx.Connect(ctx, dsn)
			if err == nil {
				conn = c
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	connect()
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			t0 := time.Now()
			var n int64
			err := conn.QueryRow(ctx, query, args()...).Scan(&n)
			lat := time.Since(t0)
			status := "ok"
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				status = classify(err)
				if status == "fatal" {
					st.errsFatal.Add(1)
				} else {
					st.errsIO.Add(1)
				}
				_ = conn.Close(context.Background())
				st.reconnects.Add(1)
				connect()
			} else {
				st.ops.Add(1)
				st.mu.Lock()
				_ = st.hist.RecordValue(lat.Microseconds())
				st.mu.Unlock()
			}
			wmu.Lock()
			fmt.Fprintf(w, "%s,%s,%.2f,%s\n", t0.UTC().Format("2006-01-02T15:04:05.000Z"), st.name, float64(lat.Microseconds())/1000, status)
			wmu.Unlock()
		}
	}
}

func main() {
	var (
		dsn      = flag.String("dsn", "", "DSN compute (через port-forward)")
		duration = flag.Duration("duration", 5*time.Minute, "")
		outDir   = flag.String("out", "out", "")
		label    = flag.String("label", "run", "")
		rows     = flag.Int("rows", 300000, "диапазон id засеянной таблицы")
	)
	flag.Parse()
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		log.Fatal(err)
	}
	f, err := os.Create(filepath.Join(*outDir, *label+"-ops.csv"))
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	defer w.Flush()
	fmt.Fprintln(w, "ts,stream,latency_ms,status")
	var wmu sync.Mutex

	ctx, cancel := context.WithTimeout(context.Background(), *duration)
	defer cancel()
	rd := &stream{name: "read", hist: hdr.New(1, 120_000_000, 3)}
	wr := &stream{name: "write", hist: hdr.New(1, 120_000_000, 3)}
	rng := rand.New(rand.NewSource(7))
	var rngMu sync.Mutex

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		// случайный диапазон далеко за пределами shared_buffers (1MB) — каждый тик ходит в PS
		runStream(ctx, rd, *dsn,
			"SELECT count(*) FROM stall WHERE id BETWEEN $1 AND $1 + 200", 25*time.Millisecond, w, &wmu,
			func() []any {
				rngMu.Lock()
				v := rng.Intn(*rows - 300)
				rngMu.Unlock()
				return []any{v}
			})
	}()
	go func() {
		defer wg.Done()
		runStream(ctx, wr, *dsn,
			"INSERT INTO stall_w (v) VALUES (md5(random()::text)) RETURNING 1", 50*time.Millisecond, w, &wmu,
			func() []any { return nil })
	}()
	wg.Wait()

	report := map[string]any{}
	for _, s := range []*stream{rd, wr} {
		s.mu.Lock()
		report[s.name] = map[string]any{
			"ops": s.ops.Load(), "errs_io": s.errsIO.Load(), "errs_fatal": s.errsFatal.Load(),
			"reconnects": s.reconnects.Load(),
			"p50_ms":     float64(s.hist.ValueAtQuantile(50)) / 1000,
			"p99_ms":     float64(s.hist.ValueAtQuantile(99)) / 1000,
			"max_ms":     float64(s.hist.Max()) / 1000,
		}
		s.mu.Unlock()
	}
	b, _ := json.MarshalIndent(report, "", "  ")
	if err := os.WriteFile(filepath.Join(*outDir, *label+"-summary.json"), b, 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(b))
}
