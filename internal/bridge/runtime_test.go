package bridge

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/importer"
	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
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
		if err = q.Finish(ctx, d, "import_failed", nil); err != nil {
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
		{"case-sensitive key", "secret", timestamp, bytes.ReplaceAll(body, []byte("manifestUrl"), []byte("ManifestUrl")), 400},
		{"unsigned timestamp format", "secret", "+" + timestamp, body, 400},
		{"encoded slash", "secret", timestamp, bytes.ReplaceAll(body, []byte("/snapshot-manifest"), []byte("/a%2Fsnapshot-manifest")), 400},
		{"embedded credentials", "secret", timestamp, bytes.ReplaceAll(body, []byte("static.example"), []byte("user@static.example")), 400},
		{"accepted", "secret", timestamp, body, 202},
		{"duplicate", "secret", timestamp, body, 202},
		{"different digest", "secret", timestamp, bytes.ReplaceAll(body, []byte(delivery().SnapshotSHA256), []byte(strings.Repeat("e", 64))), 409},
		{"different timestamp", "secret", timestamp, bytes.ReplaceAll(body, []byte("2026-11-26"), []byte("2026-11-27")), 409},
		{"different URL", "secret", timestamp, bytes.ReplaceAll(body, []byte("/snapshot-manifest"), []byte("/sub/snapshot-manifest")), 409},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/api/static-import", bytes.NewReader(tc.body))
			r.Header.Set("X-Static-Import-Timestamp", tc.stamp)
			r.Header.Set("X-Static-Import-Delivery", delivery().ID)
			r.Header.Set("X-Static-Import-Signature", Signature(tc.secret, tc.stamp, delivery().ID, tc.body))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatal("response protection missing")
			}
			if tc.name == "duplicate" && !strings.Contains(w.Body.String(), `"status":"duplicate"`) {
				t.Fatal(w.Body)
			}
			if tc.code == 409 && !strings.Contains(w.Body.String(), `"error":"delivery_conflict"`) {
				t.Fatal(w.Body)
			}
			if w.Code != tc.code {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
	counts, err := q.Counts(t.Context())
	if err != nil || counts["pending"] != 1 {
		t.Fatalf("unexpected queue %v %v", counts, err)
	}
	worker := Worker{Queue: q, Request: importer.Delivery{ManifestURL: "https://reconcile.example"}, Process: func(ctx context.Context, input importer.Delivery) (importer.Report, error) {
		expected := delivery()
		if input.ManifestURL != expected.ManifestURL || input.ExpectedSHA256 != expected.SnapshotSHA256 || input.ExpectedGeneratedAt != expected.GeneratedAt {
			t.Fatal("lost signed delivery metadata")
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("worker attempt has no deadline")
		}
		return importer.Report{Outcome: "committed", Snapshot: importer.ImportSnapshot{SHA256: "wrong", GeneratedAt: expected.GeneratedAt}}, nil
	}}
	outcome, err := worker.once(t.Context(), false)
	if err != nil || outcome != "failed" {
		t.Fatalf("mismatch accepted: %s %v", outcome, err)
	}
	if err = q.db.Model(&Delivery{}).Where("id = ?", delivery().ID).Update("next_attempt_at", 0).Error; err != nil {
		t.Fatal(err)
	}
	worker.Process = func(context.Context, importer.Delivery) (importer.Report, error) {
		return importer.Report{Outcome: "committed", Snapshot: importer.ImportSnapshot{SHA256: delivery().SnapshotSHA256, GeneratedAt: "2026-11-26T08:00:00.000+08:00"}}, nil
	}
	outcome, err = worker.once(t.Context(), false)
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

func TestWebhookAcceptsReleaseWithLegacyPagesHost(t *testing.T) {
	q := testQueue(t)
	handler := Webhook(q, "secret", "static.life-ustc.tiankaima.dev")
	body := []byte(fmt.Sprintf(`{"manifestUrl":%q,"sha256":%q,"generatedAt":%q}`,
		"https://github.com/Life-USTC/static/releases/latest/download/manifest.json",
		delivery().SnapshotSHA256, delivery().GeneratedAt))
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	r := httptest.NewRequest("POST", "/api/static-import", bytes.NewReader(body))
	r.Header.Set("X-Static-Import-Timestamp", timestamp)
	r.Header.Set("X-Static-Import-Delivery", delivery().ID)
	r.Header.Set("X-Static-Import-Signature", Signature("secret", timestamp, delivery().ID, body))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
}
func TestCanceledClaimCannotFinishRecoveredAttempt(t *testing.T) {
	q := testQueue(t)
	ctx := t.Context()
	if _, err := q.Enqueue(ctx, delivery()); err != nil {
		t.Fatal(err)
	}
	interrupt, cancel := context.WithCancel(ctx)
	worker := Worker{Queue: q, Process: func(context.Context, importer.Delivery) (importer.Report, error) {
		cancel()
		return importer.Report{}, context.Canceled
	}}
	if _, err := worker.once(interrupt, false); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var previous Delivery
	if err := q.db.First(&previous).Error; err != nil || previous.Attempts != 1 || previous.Status != "running" {
		t.Fatalf("lost interrupted claim: %+v %v", previous, err)
	}
	if err := q.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	retry, err := q.Claim(ctx)
	if err != nil || retry == nil || retry.Attempts != 2 || retry.Status != "running" {
		t.Fatalf("invalid retry: %+v %v", retry, err)
	}
	if err := q.Finish(ctx, &previous, "", []byte(`{}`)); err == nil {
		t.Fatal("earlier claimant acknowledged recovered job")
	}
	if err := q.Finish(ctx, retry, "", []byte(`{"outcome":"committed"}`)); err != nil {
		t.Fatal(err)
	}
}
func TestWorkerPollsAndReconcilesWithoutLeakingReports(t *testing.T) {
	q := testQueue(t)
	ctx := t.Context()
	calls := 0
	w := Worker{Queue: q, Request: importer.Delivery{ManifestURL: "https://test/snapshot-manifest.json"}, Process: func(_ context.Context, input importer.Delivery) (importer.Report, error) {
		calls++
		if calls == 1 && (input.ManifestURL != "https://test/snapshot-manifest.json" || input.ExpectedSHA256 != "" || input.ExpectedGeneratedAt != "") {
			t.Fatal("unexpected queued identity on reconciliation")
		}
		return importer.Report{Outcome: "committed"}, errors.New("private upstream response")
	}}
	if outcome, err := w.once(ctx, false); err != nil || outcome != "" || calls != 0 {
		t.Fatal("idle poll started an import")
	}
	if outcome, err := w.once(ctx, true); err != nil || outcome != "reconciled" || calls != 1 {
		t.Fatal("periodic reconciliation failed")
	}
	if _, err := q.Enqueue(ctx, delivery()); err != nil {
		t.Fatal(err)
	}
	if outcome, err := w.once(ctx, true); err != nil || outcome != "failed" || calls != 2 {
		t.Fatal("publication was not retried")
	}
	var item Delivery
	if err := q.db.First(&item).Error; err != nil {
		t.Fatal(err)
	}
	if item.Status != "pending" || item.LastError != "import_failed" || item.ReportJSON != "{}" || item.NextAttemptAt-item.UpdatedAt != 60 {
		t.Fatal("unsafe retry state")
	}
}

func TestWorkerReconcilesTheReleaseFromLegacyCompose(t *testing.T) {
	for _, tc := range []struct {
		name, configured, want string
		signed                 bool
	}{
		{"legacy Pages", legacyPagesManifestURL, latestReleaseManifestURL, false},
		{"custom manifest", "https://static.example/snapshot-manifest.json", "https://static.example/snapshot-manifest.json", false},
		{"signed Pages delivery", legacyPagesManifestURL, legacyPagesManifestURL, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := testQueue(t)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var wantSHA, wantGeneration string
			if tc.signed {
				job := delivery()
				job.ManifestURL = legacyPagesManifestURL
				if _, err := q.Enqueue(ctx, job); err != nil {
					t.Fatal(err)
				}
				wantSHA, wantGeneration = job.SnapshotSHA256, job.GeneratedAt
			}
			called := false
			w := Worker{Queue: q, Request: importer.Delivery{ManifestURL: tc.configured}, Process: func(_ context.Context, input importer.Delivery) (importer.Report, error) {
				called = true
				if input.ManifestURL != tc.want || input.ExpectedSHA256 != wantSHA || input.ExpectedGeneratedAt != wantGeneration {
					t.Errorf("unexpected import identity: %q, %q, %q", input.ManifestURL, input.ExpectedSHA256, input.ExpectedGeneratedAt)
				}
				cancel()
				return importer.Report{}, context.Canceled
			}}
			if err := w.Run(ctx); err != nil {
				t.Fatal(err)
			}
			if !called {
				t.Fatal("worker did not request a manifest")
			}
		})
	}
}

func TestWorkerRetainsVerifiedReceiptAfterCacheFailure(t *testing.T) {
	d := delivery()
	for _, tc := range []struct {
		name, mode, outcome, sha, generatedAt string
		verified                              bool
	}{
		{"committed", "apply", "committed", d.SnapshotSHA256, d.GeneratedAt, true},
		{"already applied", "apply", "unchanged", d.SnapshotSHA256, "2026-11-26T08:00:00+08:00", true},
		{"wrong SHA", "apply", "committed", strings.Repeat("b", 64), d.GeneratedAt, false},
		{"wrong time", "apply", "committed", d.SnapshotSHA256, "2026-11-26T00:00:00.000001Z", false},
		{"not applied", "apply", "rolled-back", d.SnapshotSHA256, d.GeneratedAt, false},
		{"wrong mode", "dry-run", "unchanged", d.SnapshotSHA256, d.GeneratedAt, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := testQueue(t)
			ctx := t.Context()
			if _, err := q.Enqueue(ctx, d); err != nil {
				t.Fatal(err)
			}
			report := importer.Report{
				Mode: tc.mode, Outcome: tc.outcome,
				Snapshot: importer.ImportSnapshot{SHA256: tc.sha, GeneratedAt: tc.generatedAt},
			}
			w := Worker{Queue: q, Process: func(context.Context, importer.Delivery) (importer.Report, error) {
				return report, errors.New("private upstream error")
			}}
			assertRetry := func(failure string, delay float64) Delivery {
				t.Helper()
				outcome, err := w.once(ctx, false)
				if err != nil || outcome != "failed" {
					t.Fatalf("outcome = %q, error = %v", outcome, err)
				}
				var item Delivery
				if err := q.db.First(&item).Error; err != nil {
					t.Fatal(err)
				}
				if item.Status != "pending" || item.LastError != failure || item.NextAttemptAt-item.UpdatedAt != delay {
					t.Fatalf("unexpected retry state: %+v", item)
				}
				return item
			}
			if !tc.verified {
				if item := assertRetry("import_failed", 60); item.ReportJSON != "{}" {
					t.Fatalf("unverified receipt persisted: %s", item.ReportJSON)
				}
				return
			}
			item := assertRetry("cache_acknowledgment_failed", 60)
			var saved importer.Report
			if err := json.Unmarshal([]byte(item.ReportJSON), &saved); err != nil || saved.Mode != report.Mode || saved.Outcome != report.Outcome || saved.Snapshot != report.Snapshot {
				t.Fatalf("incorrect database receipt: %s (%v)", item.ReportJSON, err)
			}
			if err := q.db.Model(&item).Update("next_attempt_at", 0).Error; err != nil {
				t.Fatal(err)
			}
			// A later pre-commit failure must not erase the earlier database receipt.
			report = importer.Report{}
			if retry := assertRetry("import_failed", 120); retry.ReportJSON != item.ReportJSON {
				t.Fatalf("lost earlier database receipt: %s", retry.ReportJSON)
			}
		})
	}
}

func TestWorkerRecordsManifestIdentityMismatch(t *testing.T) {
	queued := delivery()
	stamp := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	queued.GeneratedAt = stamp.Add(time.Microsecond).Format(time.RFC3339Nano)
	for _, tc := range []struct {
		name, digest, generatedAt string
	}{
		{"new publication", strings.Repeat("b", 64), stamp.Add(time.Minute).Format(time.RFC3339Nano)},
		{"different digest at the same time", strings.Repeat("b", 64), queued.GeneratedAt},
		{"different fraction within the same millisecond", queued.SnapshotSHA256, stamp.Add(2 * time.Microsecond).Format(time.RFC3339Nano)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := snapshot.Manifest{
				Version: 1, Schema: "6", GeneratedAt: tc.generatedAt, Health: "complete",
				Availability: snapshot.Availability{Curriculum: []int64{}, Exams: []int64{}},
				Snapshot:     snapshot.Artifact{SHA256: tc.digest, Size: 10},
				Compressed: snapshot.CompressedArtifact{
					Artifact: snapshot.Artifact{SHA256: strings.Repeat("c", 64), Size: 20},
					URL:      "snapshot.sqlite.gz",
				},
			}
			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
				if request.URL.Path != "/snapshot-manifest.json" {
					t.Errorf("unexpected artifact request: %s", request.URL.Path)
					http.NotFound(response, request)
					return
				}
				if err := json.NewEncoder(response).Encode(manifest); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			queue := testQueue(t)
			job := queued
			job.ManifestURL = server.URL + "/snapshot-manifest.json"
			if _, err := queue.Enqueue(t.Context(), job); err != nil {
				t.Fatal(err)
			}
			worker := Worker{Queue: queue, Process: func(ctx context.Context, request importer.Delivery) (importer.Report, error) {
				// A mismatch must be rejected before opening an import transaction.
				return request.Process(ctx, nil, server.Client())
			}}
			outcome, err := worker.once(t.Context(), false)
			if err != nil || outcome != "failed" {
				t.Fatalf("outcome = %q, error = %v", outcome, err)
			}
			var row Delivery
			if err = queue.db.First(&row, "id = ?", job.ID).Error; err != nil {
				t.Fatal(err)
			}
			if row.LastError != "manifest_identity_mismatch" || row.Status != "pending" ||
				row.Attempts != 1 || row.NextAttemptAt-row.UpdatedAt != 60 || row.ReportJSON != "{}" {
				t.Fatalf("unexpected failed delivery: %+v", row)
			}
		})
	}
}

func TestWorkerRecordsKnownPreImportFailureCategories(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{context.DeadlineExceeded, "deadline_exceeded"},
		{importer.ErrStale, "stale_publication"},
		{importer.ErrBusy, "import_lease_busy"},
		{importer.ErrConflict, "incompatible_publication"},
		{importer.ErrIdentity, "incompatible_publication"},
		{importer.ErrRevision, "incompatible_publication"},
		{errors.New("unknown private failure"), "import_failed"},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			queue := testQueue(t)
			job := delivery()
			if _, err := queue.Enqueue(t.Context(), job); err != nil {
				t.Fatal(err)
			}
			worker := Worker{Queue: queue, Process: func(context.Context, importer.Delivery) (importer.Report, error) {
				return importer.Report{}, fmt.Errorf("private diagnostic: %w", tc.err)
			}}
			outcome, err := worker.once(t.Context(), false)
			if err != nil || outcome != "failed" {
				t.Fatalf("outcome = %q, error = %v", outcome, err)
			}
			var row Delivery
			if err = queue.db.First(&row, "id = ?", job.ID).Error; err != nil {
				t.Fatal(err)
			}
			if row.LastError != tc.code || row.ReportJSON != "{}" {
				t.Fatalf("recorded outcome = %q, report = %s", row.LastError, row.ReportJSON)
			}
		})
	}
}

func TestWorkerCancellationDuringPolling(t *testing.T) {
	q := testQueue(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	w := Worker{Queue: q, Process: func(context.Context, importer.Delivery) (importer.Report, error) {
		close(entered)
		return importer.Report{Outcome: "unchanged"}, nil
	}}
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("initial reconciliation did not run")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("poll ignored cancellation")
	}
}
func TestHealthFailsClosedWhenQueueUnavailable(t *testing.T) {
	q, err := OpenQueue(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	Webhook(q, "secret", "test").ServeHTTP(recorder, httptest.NewRequest("GET", "/healthz", nil))
	if recorder.Code != 503 || strings.TrimSpace(recorder.Body.String()) != `{"error":"queue_unavailable"}` {
		t.Fatal(recorder.Body)
	}
}
