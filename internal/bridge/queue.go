package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// Delivery keeps the schema and epoch-second timestamps used by the original queue.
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

type Queue struct{ db *gorm.DB }

func OpenQueue(directory string) (*Queue, error) {
	if err := os.MkdirAll(directory, 0750); err != nil {
		return nil, err
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(directory, "queue.sqlite")+"?_journal_mode=WAL&_busy_timeout=30000&_txlock=immediate"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, err
	}
	pool, err := db.DB()
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	// Never rebuild a live queue on startup. Existing Python schema is compatible.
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

	return &Queue{db}, nil
}
func (q *Queue) Close() error {
	db, err := q.db.DB()
	if err != nil {
		return err
	}
	return db.Close()
}
func epoch() float64 { return float64(time.Now().UnixNano()) / 1e9 }
var errDeliveryConflict = errors.New("delivery ID already identifies another snapshot")

func (q *Queue) Enqueue(ctx context.Context, d Delivery) (string, error) {
	now := epoch()
	d.Status = "pending"
	d.CreatedAt = now
	d.UpdatedAt = now
	result := q.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&d)
	if result.Error != nil {
		return "", result.Error
	}
	if result.RowsAffected == 1 {
		return "queued", nil
	}
	var existing Delivery
	if err := q.db.WithContext(ctx).First(&existing, "id = ?", d.ID).Error; err != nil {
		return "", err
	}
	if existing.ManifestURL != d.ManifestURL || existing.SnapshotSHA256 != d.SnapshotSHA256 || existing.GeneratedAt != d.GeneratedAt {
		return "", errDeliveryConflict
	}
	return "duplicate", nil
}
func (q *Queue) Claim(ctx context.Context) (*Delivery, error) {
	var d Delivery
	err := q.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("status = ? AND next_attempt_at <= ?", "pending", epoch()).Order("created_at, id").First(&d).Error; err != nil {
			return err
		}
		return tx.Model(&d).Updates(map[string]any{"status": "running", "attempts": d.Attempts + 1, "updated_at": epoch()}).Error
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
func (q *Queue) Finish(ctx context.Context, id, failure string, report json.RawMessage) error {
	return q.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var d Delivery
		if err := tx.First(&d, "id = ? AND status = ?", id, "running").Error; err != nil {
			return err
		}
		status := "succeeded"
		delay := 0
		if failure != "" {
			status = "failed"
			if d.Attempts < 5 {
				status = "pending"
				delay = min(900, (1<<d.Attempts)*30)
			}
		}
		if len(report) == 0 {
			report = json.RawMessage(`{}`)
		}
		if !json.Valid(report) {
			return fmt.Errorf("invalid import report")
		}
		return tx.Model(&d).Updates(map[string]any{"status": status, "next_attempt_at": epoch() + float64(delay), "last_error": failure, "report_json": string(report), "updated_at": epoch()}).Error
	})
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
