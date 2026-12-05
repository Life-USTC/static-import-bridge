package bridge

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func testQueue(t *testing.T) *Queue {
	t.Helper()
	q, err := OpenQueue(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { q.Close() })
	return q
}
func delivery() Delivery {
	return Delivery{ID: "delivery-123456789", ManifestURL: "https://static.example/snapshot-manifest.json", SnapshotSHA256: strings.Repeat("a", 64), GeneratedAt: "2026-11-26T00:00:00Z"}
}
func TestLegacyQueueRecoveryAndRetries(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite3", filepath.Join(dir, "queue.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE deliveries(id TEXT PRIMARY KEY,manifest_url TEXT NOT NULL,snapshot_sha256 TEXT NOT NULL,generated_at TEXT NOT NULL,status TEXT NOT NULL,attempts INTEGER NOT NULL DEFAULT 0,next_attempt_at REAL NOT NULL DEFAULT 0,last_error TEXT NOT NULL DEFAULT '',report_json TEXT NOT NULL DEFAULT '',created_at REAL NOT NULL,updated_at REAL NOT NULL);
 INSERT INTO deliveries VALUES('delivery-123456789','https://static.example/snapshot-manifest.json','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','2026-11-26T00:00:00Z','running',1,0,'','',1.5,1.5);
 INSERT INTO deliveries VALUES('completed-123456789','url','hash','date','succeeded',1,0,'','{"outcome":"unchanged"}',1,1);`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	q, err := OpenQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	ctx := context.Background()
	if err = q.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	for attempt := 2; attempt <= 5; attempt++ {
		d, err := q.Claim(ctx)
		if err != nil || d == nil {
			t.Fatalf("claim %d: %v %v", attempt, d, err)
		}
		if err = q.Finish(ctx, d.ID, "import_failed", nil); err != nil {
			t.Fatal(err)
		}
		d, err = q.Claim(ctx)
		if err != nil || d != nil {
			t.Fatalf("retried without delay: %v %v", d, err)
		}
		if err = q.db.Model(&Delivery{}).Where("id = ?", delivery().ID).Update("next_attempt_at", 0).Error; err != nil {
			t.Fatal(err)
		}
	}
	counts, err := q.Counts(ctx)
	if err != nil || counts["failed"] != 1 || counts["succeeded"] != 1 {
		t.Fatalf("counts: %v %v", counts, err)
	}
	var completed Delivery
	if err = q.db.First(&completed, "id = ?", "completed-123456789").Error; err != nil {
		t.Fatal(err)
	}
	if completed.ReportJSON != `{"outcome":"unchanged"}` {
		t.Fatal("legacy report changed")
	}
}
func TestConcurrentClaim(t *testing.T) {
	dir := t.TempDir()
	a, err := OpenQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := OpenQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err = a.Enqueue(t.Context(), delivery()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan *Delivery, 2)
	errs := make(chan error, 2)
	for _, q := range []*Queue{a, b} {
		wg.Go(func() { d, err := q.Claim(t.Context()); results <- d; errs <- err })
	}
	wg.Wait()
	close(results)
	close(errs)
	count := 0
	for d := range results {
		if d != nil {
			count++
		}
	}
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if count != 1 {
		t.Fatalf("claimed %d times", count)
	}
}
func TestSignedDeliveryThroughWorker(t *testing.T) {
	// Golden value from the publisher's Python HMAC-SHA256 wire protocol.
	if got := Signature("secret", "100", "delivery-123456789", []byte(`{"generatedAt":"2026-11-26T00:00:00Z"}`)); got != "36190b735ddc39f2d1f269261b77fd3fc1d7db7ccce12afc222e0d52d7aedc03" {
		t.Fatalf("signature compatibility: %s", got)
	}

	q := testQueue(t)
	handler := Webhook(q, "secret", "static.example")
	body := []byte(fmt.Sprintf(`{"manifestUrl":%q,"sha256":%q,"generatedAt":%q}`, delivery().ManifestURL, delivery().SnapshotSHA256, delivery().GeneratedAt))
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	cases := []struct {
		name, secret, stamp string
		body                []byte
		code                int
	}{
		{"wrong signature", "wrong", timestamp, body, 401},
		{"expired", "secret", "100", body, 400},
		{"outside origin", "secret", timestamp, bytes.ReplaceAll(body, []byte("static.example"), []byte("other.example")), 400},
		{"oversized", "secret", timestamp, bytes.Repeat([]byte("x"), maxBody+1), 413},
		{"accepted", "secret", timestamp, body, 202},
		{"same delivery", "secret", timestamp, body, 202},
		{"conflicting delivery", "secret", timestamp, bytes.ReplaceAll(body, []byte(delivery().SnapshotSHA256), []byte(strings.Repeat("0", 64))), 409},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/api/static-import", bytes.NewReader(tc.body))
			r.Header.Set("X-Static-Import-Timestamp", tc.stamp)
			r.Header.Set("X-Static-Import-Delivery", delivery().ID)
			r.Header.Set("X-Static-Import-Signature", Signature(tc.secret, tc.stamp, delivery().ID, tc.body))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.code {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
	counts, err := q.Counts(t.Context())
	if err != nil || counts["pending"] != 1 {
		t.Fatalf("unexpected queue %v %v", counts, err)
	}
	worker := Worker{Queue: q, Import: func(context.Context, Delivery) (json.RawMessage, error) {
		return json.RawMessage(`{"snapshot":{"sha256":"wrong","generatedAt":"2026-11-26T00:00:00Z"}}`), nil
	}}
	outcome, err := worker.Once(t.Context(), false)
	if err != nil || outcome != "failed" {
		t.Fatalf("mismatch accepted: %s %v", outcome, err)
	}
	if err = q.db.Model(&Delivery{}).Where("id = ?", delivery().ID).Update("next_attempt_at", 0).Error; err != nil {
		t.Fatal(err)
	}
	worker.Import = func(context.Context, Delivery) (json.RawMessage, error) {
		return json.Marshal(map[string]any{"snapshot": map[string]string{"sha256": delivery().SnapshotSHA256, "generatedAt": "2026-11-26T08:00:00.000+08:00"}})
	}
	outcome, err = worker.Once(t.Context(), false)
	if err != nil || outcome != "succeeded" {
		t.Fatalf("%s %v", outcome, err)
	}
	status, err := q.Enqueue(t.Context(), delivery())
	if err != nil || status != "duplicate" {
		t.Fatalf("replay: %s %v", status, err)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "/healthz", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"succeeded":1`) {
		t.Fatal(w.Body)
	}
}
func TestCancellationStopsImportProcess(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	pidfile := filepath.Join(t.TempDir(), "pid")
	cmd := exec.CommandContext(ctx, "sh", "-c", `sleep 60 & echo $! > "$1"; wait`, "test", pidfile)
	done := make(chan error, 1)
	go func() { done <- runCommand(cmd) }()
	deadline := time.Now().Add(5 * time.Second)
	var childPID string
	for {
		data, _ := os.ReadFile(pidfile)
		childPID = strings.TrimSpace(string(data))
		if pid, err := strconv.Atoi(childPID); err == nil && pid > 0 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("child not started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("process succeeded after cancellation")
		}
	case <-time.After(6 * time.Second):
		t.Fatal("cancellation did not stop process group")
	}
	// A killed child may briefly be a zombie until the host's init reaps it.
	deadline = time.Now().Add(time.Second)
	for {
		stat, err := os.ReadFile("/proc/" + childPID + "/stat")
		if os.IsNotExist(err) || strings.Contains(string(stat), ") Z ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child still alive: %s (%v)", stat, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
