package bridge

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/importer"
)

func TestWorkerKeepsPollAfterEmptyHint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		q := testQueue(t)
		hints := make(chan struct{})
		var claimed []string
		w := Worker{Queue: q, Process: func(_ context.Context, d importer.Delivery) (importer.Report, error) {
			claimed = append(claimed, d.ExpectedSHA256)
			return importer.Report{Outcome: "unchanged", Snapshot: importer.ImportSnapshot{
				SHA256: d.ExpectedSHA256, GeneratedAt: d.ExpectedGeneratedAt,
			}}, nil
		}}
		done := make(chan error, 1)
		go func() { done <- w.poll(ctx, hints) }()
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()

		enqueue := func(id string) string {
			t.Helper()
			job := delivery()
			job.ID += id
			job.SnapshotSHA256 = id + job.SnapshotSHA256[1:]
			if state, err := q.Enqueue(ctx, job); err != nil || state != "queued" {
				t.Fatalf("enqueue: %s %v", state, err)
			}
			return job.SnapshotSHA256
		}
		check := func(count int, want string) {
			t.Helper()
			synctest.Wait()
			if len(claimed) != count || claimed[count-1] != want {
				t.Fatalf("expected %d calls ending with %q, got %v", count, want, claimed)
			}
		}

		check(1, "") // initial reconciliation
		first := enqueue("1")
		hints <- struct{}{}
		check(2, first)

		// The worker's own write can generate an empty check. Lose the
		// next notification and exercise both original polling deadlines.
		missNextHint := func(id string, count int, delay time.Duration) {
			t.Helper()
			time.Sleep(100 * time.Millisecond)
			hints <- struct{}{}
			synctest.Wait()
			next := enqueue(id)
			time.Sleep(delay - 100*time.Millisecond)
			check(count, next)
		}
		missNextHint("2", 3, 500*time.Millisecond)
		time.Sleep(500 * time.Millisecond)
		synctest.Wait() // enter idle polling
		missNextHint("3", 4, 5*time.Second)

		time.Sleep(5 * time.Minute)
		hints <- struct{}{}
		check(5, "") // empty hints did not defer manifest reconciliation
	})
}
