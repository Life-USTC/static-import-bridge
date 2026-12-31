package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/importer"
)

const (
	legacyPagesManifestURL   = "https://static.life-ustc.tiankaima.dev/snapshot-manifest.json"
	latestReleaseManifestURL = "https://github.com/Life-USTC/static/releases/latest/download/manifest.json"
)

// One worker owns a queue. The default manifest is reconciled periodically
// even if no publisher notification arrives.
type Worker struct {
	Queue   *Queue
	Request importer.Delivery
	Process func(context.Context, importer.Delivery) (importer.Report, error)
}

func (w Worker) Run(ctx context.Context) error {
	if err := w.Queue.Recover(ctx); err != nil {
		return errors.New("cannot recover interrupted deliveries")
	}
	// Image updates keep the installed Compose file. Reconcile the current
	// Release when that file still points to the retired Pages manifest.
	if w.Request.ManifestURL == legacyPagesManifestURL {
		w.Request.ManifestURL = latestReleaseManifestURL
	}
	hints, stop := watchQueue(w.Queue.directory)
	defer stop()
	return w.poll(ctx, hints)
}

func (w Worker) poll(ctx context.Context, hints <-chan struct{}) error {
	var reconcileAt time.Time
	var poll <-chan time.Time
	for ctx.Err() == nil {
		outcome, err := w.once(ctx, !time.Now().Before(reconcileAt))
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			// Restart under the supervisor so an interrupted acknowledgment
			// is recovered before the next claim.
			return errors.New("cannot persist delivery state")
		}
		// A failed signed delivery keeps an established fallback deadline.
		// At startup, wait before making another manifest request after a failure.
		if outcome == "succeeded" || outcome == "reconciled" || (outcome == "failed" && reconcileAt.IsZero()) {
			reconcileAt = time.Now().Add(5 * time.Minute)
		}
		// An early hint can lead to an empty claim. Keep the original
		// poll due, especially the short check after a completed job.
		if poll == nil || outcome != "" {
			wait := 5 * time.Second
			if outcome != "" && outcome != "reconciled" {
				wait = 500 * time.Millisecond
			}
			poll = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-hints:
		case <-poll:
			poll = nil
		}
	}
	return nil
}

func (w Worker) once(ctx context.Context, reconcile bool) (string, error) {
	job, err := w.Queue.Claim(ctx)
	if err != nil {
		return "", err
	}
	if job == nil && !reconcile {
		return "", nil
	}
	request := w.Request
	if job != nil {
		// Verify both signed fields before any artifact download, transaction
		// or cache acknowledgment.
		request.ManifestURL = job.ManifestURL
		request.ExpectedSHA256 = job.SnapshotSHA256
		request.ExpectedGeneratedAt = job.GeneratedAt
	}
	attempt, cancel := context.WithTimeout(ctx, 45*time.Minute)
	report, importErr := w.Process(attempt, request)
	cancel()
	if ctx.Err() != nil {
		// Leave the row running so recovery can retry the same delivery.
		return "", ctx.Err()
	}
	matches := job != nil && samePublication(job, report)
	failure := ""
	if importErr != nil {
		// Process returns an applied report with an error only once the
		// database has confirmed the generation and cache acknowledgment failed.
		applied := report.Mode == "apply" && (report.Outcome == "committed" || report.Outcome == "unchanged") && (job == nil || matches)
		// Database errors, HTTP bodies and connection details stay out of
		// both the persistent queue and the process log.
		code, reason := failureDetails(applied, importErr)
		log.Print("static import failed: ", reason)
		if job == nil {
			return "reconciled", nil
		}
		if !applied {
			return "failed", w.Queue.Finish(ctx, job, code, nil)
		}
		failure = code
	}
	if job == nil {
		log.Print("static import: ", report.Outcome)
		return "reconciled", nil
	}
	if !matches {
		log.Print("static import failed: snapshot identity mismatch")
		return "failed", w.Queue.Finish(ctx, job, "snapshot_identity_mismatch", nil)
	}
	body, err := json.Marshal(report)
	if err != nil {
		return "", err
	}
	if err = w.Queue.Finish(ctx, job, failure, body); err != nil {
		return "", err
	}
	if failure != "" {
		return "failed", nil
	}
	log.Print("static import: ", report.Outcome)
	return "succeeded", nil
}

func samePublication(job *Delivery, report importer.Report) bool {
	expected, err := time.Parse(time.RFC3339Nano, job.GeneratedAt)
	if err != nil || job.SnapshotSHA256 != report.Snapshot.SHA256 {
		return false
	}
	actual, err := time.Parse(time.RFC3339Nano, report.Snapshot.GeneratedAt)
	return err == nil && expected.Equal(actual)
}

func failureDetails(applied bool, err error) (code, reason string) {
	switch {
	case applied:
		return "cache_acknowledgment_failed", "cache acknowledgment failed"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded", "deadline exceeded"
	case errors.Is(err, importer.ErrDeliveryManifestMismatch):
		return "manifest_identity_mismatch", "published manifest differs from queued delivery"
	case errors.Is(err, importer.ErrStale):
		return "stale_publication", "stale publication"
	case errors.Is(err, importer.ErrBusy):
		return "import_lease_busy", "import lease busy"
	case errors.Is(err, importer.ErrConflict), errors.Is(err, importer.ErrIdentity), errors.Is(err, importer.ErrRevision):
		return "incompatible_publication", "incompatible publication"
	default:
		return "import_failed", "publication could not be imported"
	}
}
