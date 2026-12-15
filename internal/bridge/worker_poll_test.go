package bridge

import (
	"context"
	"slices"
	"sync"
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

func TestWorkerReconciliationDeadline(t *testing.T) {
	type checkpoint struct {
		at         time.Duration
		reconciles []time.Duration
		attempts   int
	}
	for _, tc := range []struct {
		name        string
		jobAt       time.Duration
		jobFailure  error
		scanFailure error
		checks      []checkpoint
	}{
		{
			name:       "failed delivery keeps the existing deadline",
			jobAt:      time.Second,
			jobFailure: importer.ErrDeliveryManifestMismatch,
			checks: []checkpoint{
				{30 * time.Second, []time.Duration{0}, 1},
				{5*time.Minute + 5*time.Second, []time.Duration{0, 5 * time.Minute}, 3},
				{12*time.Minute + 20*time.Second, []time.Duration{0, 5 * time.Minute, 10 * time.Minute}, 4},
			},
		},
		{
			name:       "failed startup delivery does not trigger an immediate fallback",
			jobFailure: importer.ErrDeliveryManifestMismatch,
			checks: []checkpoint{
				{30 * time.Second, nil, 1},
				{5*time.Minute + 5*time.Second, []time.Duration{5 * time.Minute}, 3},
			},
		},
		{
			name:  "successful delivery moves the deadline",
			jobAt: 2 * time.Minute,
			checks: []checkpoint{
				{5*time.Minute + 5*time.Second, []time.Duration{0}, 1},
				{7*time.Minute + 5*time.Second, []time.Duration{0, 7 * time.Minute}, 1},
			},
		},
		{
			name:        "failed reconciliation keeps its own cadence",
			jobAt:       -1,
			scanFailure: context.DeadlineExceeded,
			checks: []checkpoint{
				{30 * time.Second, []time.Duration{0}, 0},
				{10*time.Minute + 5*time.Second, []time.Duration{0, 5 * time.Minute, 10 * time.Minute}, 0},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				q := testQueue(t)
				job := delivery()
				enqueue := func() {
					t.Helper()
					if state, err := q.Enqueue(ctx, job); err != nil || state != "queued" {
						t.Fatalf("enqueue: %s %v", state, err)
					}
				}
				if tc.jobAt == 0 {
					enqueue()
				}
				started := time.Now()
				var mu sync.Mutex
				var observed []time.Duration
				w := Worker{Queue: q, Process: func(_ context.Context, d importer.Delivery) (importer.Report, error) {
					if d.ExpectedSHA256 == "" {
						mu.Lock()
						observed = append(observed, time.Since(started))
						mu.Unlock()
						if tc.scanFailure != nil {
							return importer.Report{}, tc.scanFailure
						}
						return importer.Report{Outcome: "unchanged"}, nil
					}
					if tc.jobFailure != nil {
						return importer.Report{}, tc.jobFailure
					}
					return importer.Report{Mode: "apply", Outcome: "unchanged", Snapshot: importer.ImportSnapshot{
						SHA256: d.ExpectedSHA256, GeneratedAt: d.ExpectedGeneratedAt,
					}}, nil
				}}
				hints := make(chan struct{})
				done := make(chan error, 1)
				go func() { done <- w.poll(ctx, hints) }()
				defer func() {
					cancel()
					if err := <-done; err != nil {
						t.Error(err)
					}
				}()
				if tc.jobAt > 0 {
					time.Sleep(tc.jobAt)
					enqueue()
					hints <- struct{}{}
				}
				var reconciles []time.Duration
				for _, check := range tc.checks {
					time.Sleep(check.at - time.Since(started))
					synctest.Wait()
					mu.Lock()
					reconciles = slices.Clone(observed)
					mu.Unlock()
					if len(reconciles) != len(check.reconciles) {
						t.Errorf("at %s: reconciled at %v, want %v (within one idle poll)", check.at, reconciles, check.reconciles)
					} else {
						for i, due := range check.reconciles {
							if reconciles[i] < due || reconciles[i] > due+5*time.Second {
								t.Errorf("reconciliation at %s, want [%s, %s]", reconciles[i], due, due+5*time.Second)
							}
						}
					}
					if tc.jobAt >= 0 {
						var stored Delivery
						if err := q.db.First(&stored, "id = ?", job.ID).Error; err != nil {
							t.Fatal(err)
						}
						if stored.Attempts != check.attempts {
							t.Errorf("at %s: %d signed attempts, want %d", check.at, stored.Attempts, check.attempts)
						}
					}
				}
				t.Logf("fallback reconciliation times: %v", reconciles)
			})
		})
	}
}
