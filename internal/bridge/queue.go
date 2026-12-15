package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// Delivery keeps the on-disk schema and epoch seconds used by deployed queues.
// Server database migrations remain owned by Server; this database is bridge-local.
type Delivery struct {
	ID             string  `gorm:"primaryKey;type:text"`
	ManifestURL    string  `gorm:"not null;type:text"`
	SnapshotSHA256 string  `gorm:"column:snapshot_sha256;not null;type:text"`
	GeneratedAt    string  `gorm:"not null;type:text"`
	Status         string  `gorm:"not null;type:text"`
	Attempts       int     `gorm:"not null;default:0"`
	NextAttemptAt  float64 `gorm:"not null;default:0"`
	LastError      string  `gorm:"not null;default:'';type:text"`
	ReportJSON     string  `gorm:"column:report_json;not null;default:'';type:text"`
	CreatedAt      float64 `gorm:"not null;autoCreateTime:false"`
	UpdatedAt      float64 `gorm:"not null;autoUpdateTime:false"`
}

const queueFile = "queue.sqlite"

type Queue struct {
	db        *gorm.DB
	directory string
}

func OpenQueue(directory string) (*Queue, error) {
	if err := os.MkdirAll(directory, 0750); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(directory, queueFile))
	if err != nil {
		return nil, err
	}
	// Acquire a write lock before selecting a job. Two claimants must never
	// observe the same pending row, even through separate process connections.
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "_journal_mode=WAL&_busy_timeout=30000&_txlock=immediate"}
	db, err := gorm.Open(sqlite.Open(uri.String()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, err
	}
	pool, err := db.DB()
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	// Never migrate an existing queue. A previous image must still be able
	// to resume the same deliveries after rollback.
	err = db.Transaction(func(tx *gorm.DB) error {
		if !tx.Migrator().HasTable(&Delivery{}) {
			return tx.Migrator().CreateTable(&Delivery{})
		}
		return nil
	})
	if err != nil {
		pool.Close()
		return nil, err
	}

	return &Queue{db: db, directory: filepath.Dir(path)}, nil
}

func (q *Queue) Close() error {
	db, err := q.db.DB()
	if err != nil {
		return err
	}
	return db.Close()
}

func epoch() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func (q *Queue) Enqueue(ctx context.Context, d Delivery) (string, error) {
	now := epoch()
	d.Status = "pending"
	d.CreatedAt = now
	d.UpdatedAt = now
	insert := q.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&d)
	if insert.Error != nil {
		return "", insert.Error
	}
	if insert.RowsAffected == 1 {
		return "queued", nil
	}
	var existing Delivery
	if err := q.db.WithContext(ctx).First(&existing, "id = ?", d.ID).Error; err != nil {
		return "", err
	}
	if existing.ManifestURL != d.ManifestURL || existing.SnapshotSHA256 != d.SnapshotSHA256 || existing.GeneratedAt != d.GeneratedAt {
		return "conflict", nil
	}
	return "duplicate", nil
}

func (q *Queue) Claim(ctx context.Context) (*Delivery, error) {
	var d Delivery
	err := q.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("status = ? AND next_attempt_at <= ?", "pending", epoch()).Order("created_at, id").First(&d).Error; err != nil {
			return err
		}
		d.Attempts++
		d.Status, d.UpdatedAt = "running", epoch()
		return tx.Model(&d).Select("Status", "Attempts", "UpdatedAt").Updates(&d).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (q *Queue) Recover(ctx context.Context) error {
	return q.db.WithContext(ctx).Model(&Delivery{}).Where("status = ?", "running").Updates(map[string]any{"status": "pending", "next_attempt_at": 0}).Error
}

// Finish is conditional on the exact claim. A stalled worker cannot
// acknowledge a newer attempt issued by a recovering worker.
func (q *Queue) Finish(ctx context.Context, d *Delivery, failure string, report json.RawMessage) error {
	status, now := "succeeded", epoch()
	next := now
	if failure != "" {
		status = "failed"
		if d.Attempts < 5 {
			status = "pending"
			next += float64(min(900, (1<<d.Attempts)*30))
		}
		// A failed attempt without a new report leaves any prior receipt
		// for this delivery intact.
		if report == nil {
			report = json.RawMessage(d.ReportJSON)
			if !json.Valid(report) {
				report = json.RawMessage(`{}`)
			}
		}
	}
	if !json.Valid(report) {
		return fmt.Errorf("invalid import report")
	}
	result := q.db.WithContext(ctx).Model(&Delivery{}).
		Where("id = ? AND status = ? AND attempts = ?", d.ID, "running", d.Attempts).
		Updates(map[string]any{"status": status, "next_attempt_at": next, "last_error": failure, "report_json": string(report), "updated_at": now})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("delivery claim is no longer current")
	}
	return nil
}

func (q *Queue) Counts(ctx context.Context) (map[string]int64, error) {
	var rows []struct {
		Status string
		Count  int64
	}
	err := q.db.WithContext(ctx).Model(&Delivery{}).Select("status, count(*) AS count").Group("status").Scan(&rows).Error
	counts := map[string]int64{}
	for _, row := range rows {
		counts[row.Status] = row.Count
	}
	return counts, err
}
