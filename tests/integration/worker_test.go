package integration

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/mattn/go-sqlite3"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func database(t *testing.T, driver, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	must(t, err)
	t.Cleanup(func() { db.Close() })
	return db
}
func execute(t *testing.T, db *sql.DB, sql string, args ...any) sql.Result {
	t.Helper()
	r, err := db.ExecContext(t.Context(), sql, args...)
	must(t, err)
	return r
}
func scalar[T any](t *testing.T, db *sql.DB, query string, args ...any) T {
	t.Helper()
	var value T
	must(t, db.QueryRowContext(t.Context(), query, args...).Scan(&value))
	return value
}

type worker struct {
	process *os.Process
	done    chan struct{}
	err     error
}

func startWorker(t *testing.T, binary, root, origin string) *worker {
	t.Helper()
	// Do not inherit database owner credentials from the test runner.
	cmd := exec.Command(binary, "worker")
	cmd.Env = []string{
		"DATABASE_URL=" + os.Getenv("BRIDGE_TEST_DATABASE_URL"),
		"STATIC_IMPORT_QUEUE_DIR=" + root,
		"STATIC_SNAPSHOT_CACHE_DIR=" + filepath.Join(root, "cache"),
		"STATIC_SNAPSHOT_MANIFEST_URL=" + origin + "/snapshot-manifest.json",
		"APP_PUBLIC_ORIGIN=" + origin,
		"EDGE_CACHE_PURGE_SECRET=fixture",
		"GOMAXPROCS=1",
	}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	must(t, cmd.Start())
	w := &worker{process: cmd.Process, done: make(chan struct{})}
	go func() { w.err = cmd.Wait(); close(w.done) }()
	t.Cleanup(func() {
		select {
		case <-w.done:
			return
		default:
		}
		w.process.Signal(syscall.SIGTERM)
		select {
		case <-w.done:
			if w.err != nil {
				t.Errorf("worker shutdown: %v", w.err)
			}
		case <-time.After(10 * time.Second):
			w.process.Kill()
			<-w.done
			t.Error("worker did not stop after SIGTERM")
		}
	})
	return w
}

func (w *worker) until(t *testing.T, description string, condition func() bool) {
	t.Helper()
	deadline := time.After(2 * time.Minute)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for !condition() {
		select {
		case <-w.done:
			t.Fatalf("worker exited before %s: %v", description, w.err)
		case <-deadline:
			t.Fatalf("timed out waiting for %s", description)
		case <-tick.C:
		}
	}
}

func (w *worker) completed(t *testing.T, q *sql.DB, id string, attempts int, current *publication, outcome string) {
	t.Helper()
	var status, lastError, payload string
	var claims int
	w.until(t, id, func() bool {
		must(t, q.QueryRowContext(t.Context(), `SELECT status,attempts,last_error,report_json FROM deliveries WHERE id=?`, id).
			Scan(&status, &claims, &lastError, &payload))
		if status == "failed" || claims > attempts {
			t.Fatalf("%s: %s on attempt %d (%s)", id, status, claims, lastError)
		}
		return status == "succeeded"
	})
	var report struct {
		Outcome  string
		Snapshot struct{ SHA256, GeneratedAt string }
	}
	must(t, json.Unmarshal([]byte(payload), &report))
	if lastError != "" || claims != attempts || report.Outcome != outcome || report.Snapshot.SHA256 != current.sha || report.Snapshot.GeneratedAt != current.generated {
		t.Fatalf("%s: unexpected attempt %d, error %q or publication report %+v", id, claims, lastError, report)
	}
}

func (w *worker) checkMemory(t *testing.T, generation, size int) {
	t.Helper()
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", w.process.Pid))
	must(t, err)
	field := func(key string) int {
		match := regexp.MustCompile(`(?m)^` + key + `:\s+(\d+)\s+kB$`).FindSubmatch(status)
		if len(match) != 2 {
			t.Fatalf("no %s in worker status", key)
		}
		kib, err := strconv.Atoi(string(match[1]))
		must(t, err)
		return kib
	}
	peak, rss := field("VmHWM"), field("VmRSS")
	t.Logf("generation %d snapshot %d bytes, RSS %d KiB, peak %d KiB", generation, size, rss, peak)
	if peak <= 0 || peak >= 2500*1024 {
		t.Fatalf("worker peak %d KiB exceeds the 2500 MiB limit", peak)
	}
}
