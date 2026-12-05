package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

type Importer func(context.Context, Delivery) (json.RawMessage, error)
type Worker struct {
	Queue    *Queue
	Manifest string
	Import   Importer
}

func (w Worker) Once(ctx context.Context, reconcile bool) (string, error) {
	d, err := w.Queue.Claim(ctx)
	if err != nil {
		return "", err
	}
	if d == nil {
		if !reconcile {
			return "idle", nil
		}
		_, err = w.Import(ctx, Delivery{ManifestURL: w.Manifest})
		return "reconciled", err
	}
	report, importErr := w.Import(ctx, *d)
	// Keep interrupted work recoverable rather than consuming another retry on shutdown.
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	failure := ""
	if importErr != nil {
		failure = "import_failed"
	} else {
		var value struct {
			Snapshot struct {
				SHA256      string `json:"sha256"`
				GeneratedAt string `json:"generatedAt"`
			} `json:"snapshot"`
		}
		decodeErr := json.Unmarshal(report, &value)
		expectedTime, expectedErr := time.Parse(time.RFC3339Nano, d.GeneratedAt)
		actualTime, actualErr := time.Parse(time.RFC3339Nano, value.Snapshot.GeneratedAt)
		if decodeErr != nil || value.Snapshot.SHA256 != d.SnapshotSHA256 || expectedErr != nil || actualErr != nil || !actualTime.Equal(expectedTime) {
			failure = "snapshot_identity_mismatch"
		}
	}
	if failure != "" {
		report = nil
	}
	if err := w.Queue.Finish(ctx, d.ID, failure, report); err != nil {
		return "", err
	}
	if failure != "" {
		return "failed", nil
	}
	return "succeeded", nil
}
func (w Worker) Run(ctx context.Context) error {
	if err := w.Queue.Recover(ctx); err != nil {
		return err
	}
	next := time.Time{}
	for ctx.Err() == nil {
		outcome, err := w.Once(ctx, !time.Now().Before(next))
		if ctx.Err() != nil {
			break
		}
		if outcome != "idle" || err != nil {
			next = time.Now().Add(5 * time.Minute)
		}
		if err != nil {
			log.Print("static import: operation failed")
		} else if outcome != "idle" {
			log.Printf("static import: %s", outcome)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
	return nil
}
func runCommand(command *exec.Cmd) error {
	// Bun can spawn subprocesses. Cancel the entire group so shutdown cannot leave
	// an importer running after the queue worker exits.
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	command.WaitDelay = 5 * time.Second
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	return command.Run()
}
func NewImporter(root, queueDir, cacheDir string) Importer {
	return func(parent context.Context, d Delivery) (json.RawMessage, error) {
		ctx, cancel := context.WithTimeout(parent, 45*time.Minute)
		defer cancel()
		id := d.ID
		if id == "" {
			id = "reconcile"
		}
		reportPath := filepath.Join(queueDir, "report-"+id+".json")
		if err := pruneCache(cacheDir, 2*1024*1024*1024); err != nil {
			return nil, err
		}
		if err := os.Remove(reportPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		defer os.Remove(reportPath)
		command := exec.CommandContext(ctx, "bun", "--smol", "run", "src/static-loader/manifest-cli.ts")
		command.Dir = root
		command.Env = append(os.Environ(),
			"STATIC_DELIVERY_SHA256="+d.SnapshotSHA256,
			"STATIC_DELIVERY_GENERATED_AT="+d.GeneratedAt,
			"STATIC_SNAPSHOT_MANIFEST_URL="+d.ManifestURL,
			"STATIC_SNAPSHOT_CACHE_DIR="+cacheDir,
			"STATIC_LOADER_STATS_FILE="+reportPath,
			"STATIC_LOADER_DRY_RUN=false",
		)
		if err := runCommand(command); err != nil {
			return nil, fmt.Errorf("import process failed: %w", err)
		}
		report, err := os.ReadFile(reportPath)
		if err != nil {
			return nil, err
		}
		if !json.Valid(report) {
			return nil, errors.New("invalid report")
		}
		return report, nil
	}
}
func pruneCache(directory string, maximum int64) error {
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var files []os.FileInfo
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files = append(files, info)
	}
	slices.SortFunc(files, func(a, b os.FileInfo) int { return b.ModTime().Compare(a.ModTime()) })
	var retained int64
	for _, file := range files {
		if retained+file.Size() <= maximum {
			retained += file.Size()
		} else if err := os.Remove(filepath.Join(directory, file.Name())); err != nil {
			return err
		}
	}
	return nil
}
