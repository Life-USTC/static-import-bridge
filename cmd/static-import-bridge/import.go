package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/bridge"
	"github.com/Life-USTC/static-import-bridge/internal/importer"
)

func boolSetting(name string) (bool, error) {
	value, present := os.LookupEnv(name)
	if !present {
		return false, nil
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	default:
		return false, fmt.Errorf("%s must be true, false, 1 or 0", name)
	}
}

func importCommand(ctx context.Context, mode string) error {
	request := importer.Delivery{
		ManifestURL: strings.TrimSpace(os.Getenv("STATIC_SNAPSHOT_MANIFEST_URL")),
		Purge:       importer.CachePurge{Origin: os.Getenv("APP_PUBLIC_ORIGIN"), Secret: os.Getenv("EDGE_CACHE_PURGE_SECRET")},
	}
	path := os.Getenv("STATIC_SNAPSHOT_PATH")
	if mode == "load" {
		if path == "" {
			return errors.New("STATIC_SNAPSHOT_PATH required")
		}
	} else if request.ManifestURL == "" {
		return errors.New("STATIC_SNAPSHOT_MANIFEST_URL required")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL required")
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		// Respect an explicit operator budget. Leave space for SQLite, the
		// PostgreSQL driver and the compressed artifact in the worker cgroup.
		debug.SetMemoryLimit(896 << 20)
	}
	connect, cancel := context.WithTimeout(ctx, 30*time.Second)
	db, err := importer.Open(connect, dsn)
	cancel()
	if err != nil {
		return err
	}
	pool, err := db.DB()
	if err != nil {
		return errors.New("importer database unavailable")
	}
	defer pool.Close()
	client := &http.Client{Timeout: 15 * time.Minute}
	defer client.CloseIdleConnections()
	if mode == "worker" {
		queue, err := openQueue()
		if err != nil {
			return err
		}
		defer queue.Close()
		limit := int64(2 << 30)
		request.CacheDir = env("STATIC_SNAPSHOT_CACHE_DIR", "/cache")
		request.CacheLimitBytes = &limit
		request.Reuse = &importer.AcademicCache{}
		worker := bridge.Worker{
			Queue: queue, Request: request,
			Process: func(ctx context.Context, d importer.Delivery) (importer.Report, error) {
				report, err := d.Process(ctx, db, client)
				// Publications are infrequent. Release the discarded plan before
				// sleeping, keeping only the verified summaries needed by the next job.
				if report.Outcome == "committed" {
					debug.FreeOSMemory()
				}
				return report, err
			},
		}
		return worker.Run(ctx)
	}
	request.DryRun, err = boolSetting("STATIC_LOADER_DRY_RUN")
	if err != nil {
		return err
	}
	request.Purge.AllowSkip, err = boolSetting("ALLOW_SKIPPING_POST_IMPORT_CACHE_PURGE")
	if err != nil {
		return err
	}
	var report importer.Report
	if mode == "load" {
		report, err = importer.ImportFile(ctx, db, client, path, request.DryRun, request.Purge)
	} else {
		request.CacheDir = env("STATIC_SNAPSHOT_CACHE_DIR", ".static-snapshots")
		request.ExpectedSHA256 = os.Getenv("STATIC_DELIVERY_SHA256")
		request.ExpectedGeneratedAt = os.Getenv("STATIC_DELIVERY_GENERATED_AT")
		report, err = request.Process(ctx, db, client)
	}
	// A failed cache acknowledgment can follow a committed import. Retain the
	// committed report for recovery without printing arbitrary upstream errors.
	if report.Outcome != "" {
		body, encodeErr := json.MarshalIndent(report, "", "  ")
		if encodeErr != nil {
			return encodeErr
		}
		fmt.Println(string(body))
		if target := os.Getenv("STATIC_LOADER_STATS_FILE"); target != "" {
			if writeErr := os.WriteFile(target, body, 0600); writeErr != nil {
				return errors.New("cannot write import report")
			}
		}
	}
	if err != nil {
		if report.Outcome != "" {
			return errors.New("cache acknowledgment failed")
		}
		return errors.New("static import failed")
	}
	return nil
}
