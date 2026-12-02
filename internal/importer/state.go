// Package importer applies snapshots to the Server-owned database contract.
package importer

import (
	"context"
	"errors"
	"regexp"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

const TransformRevision = 9

var ErrBusy = errors.New("another static import is running")
var ErrStale = errors.New("snapshot predates committed generation")
var ErrConflict = errors.New("snapshot timestamp already has a different digest")
var ErrRevision = errors.New("transform revision predates committed revision")
var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

// State maps the Prisma-owned names explicitly; this package never runs DDL.
type State struct {
	ID            string     `gorm:"column:id;primaryKey"`
	GeneratedAt   time.Time  `gorm:"column:snapshotGeneratedAt"`
	YoungSyncedAt *time.Time `gorm:"column:youngSyncedAt"`
	SHA256        string     `gorm:"column:snapshotSha256"`
	Revision      int        `gorm:"column:transformRevision"`
	CreatedAt     time.Time  `gorm:"column:createdAt"`
	UpdatedAt     time.Time  `gorm:"column:updatedAt"`
}

func (State) TableName() string { return "StaticImportState" }

type Generation struct {
	GeneratedAt time.Time
	SHA256      string
	Revision    int
}

func (g Generation) validate() error {
	if g.GeneratedAt.IsZero() || !digest.MatchString(g.SHA256) || g.Revision < 1 {
		return errors.New("invalid snapshot generation")
	}
	return nil
}

// Allows retains the existing transform/digest replay semantics, including a
// newer timestamp with the same digest being unchanged at the same revision.
func Allows(current *State, incoming Generation) (bool, error) {
	if err := incoming.validate(); err != nil {
		return false, err
	}
	if current == nil {
		return false, nil
	}
	if incoming.Revision < current.Revision {
		return false, ErrRevision
	}
	// Prisma's Date values and PostgreSQL timestamp(3) share millisecond precision.
	incomingTime := incoming.GeneratedAt.Truncate(time.Millisecond)
	currentTime := current.GeneratedAt.Truncate(time.Millisecond)
	if incomingTime.Before(currentTime) {
		return false, ErrStale
	}
	if incomingTime.Equal(currentTime) && incoming.SHA256 != current.SHA256 {
		return false, ErrConflict
	}
	return incoming.SHA256 == current.SHA256 && incoming.Revision == current.Revision, nil
}
func Open(ctx context.Context, dsn string) (*gorm.DB, error) {
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent), DisableAutomaticPing: true})
	if err != nil {
		return nil, errors.New("invalid importer database configuration")
	}
	pool, err := db.DB()
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(2)
	pool.SetMaxIdleConns(2)
	pool.SetConnMaxLifetime(5 * time.Minute)
	if err = pool.PingContext(ctx); err != nil {
		pool.Close()
		return nil, errors.New("importer database connection failed")
	}
	return db, nil
}

// Transaction holds the same advisory key used by the existing Bun importer.
// PostgreSQL releases it on commit, rollback, connection loss or cancellation.
func Transaction(ctx context.Context, db *gorm.DB, work func(*gorm.DB) error) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var acquired bool
		if err := tx.Raw("SELECT pg_try_advisory_xact_lock(hashtext('life-ustc'), hashtext('static-loader'))").Scan(&acquired).Error; err != nil {
			return err
		}
		if !acquired {
			return ErrBusy
		}
		return work(tx)
	})
}
func Check(tx *gorm.DB, incoming Generation) (bool, error) {
	var state State
	err := tx.First(&state, "id = ?", "global").Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Allows(nil, incoming)
	}
	if err != nil {
		return false, err
	}
	return Allows(&state, incoming)
}
func Record(tx *gorm.DB, id string, incoming Generation, youngSyncedAt *time.Time) error {
	if err := incoming.validate(); err != nil {
		return err
	}
	if id == "" {
		id = "global"
	}
	// Server uses timestamp(3) without a timezone. Normalize before binding
	// so pgx preserves the instant, including callers supplying non-UTC times.
	generatedAt := incoming.GeneratedAt.UTC().Truncate(time.Millisecond)
	if youngSyncedAt != nil {
		normalized := youngSyncedAt.UTC().Truncate(time.Millisecond)
		youngSyncedAt = &normalized
	}
	state := State{ID: id, GeneratedAt: generatedAt, SHA256: incoming.SHA256, Revision: incoming.Revision, YoungSyncedAt: youngSyncedAt}
	columns := []string{"snapshotGeneratedAt", "snapshotSha256", "transformRevision", "updatedAt"}
	if youngSyncedAt != nil {
		columns = append(columns, "youngSyncedAt")
	}
	return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoUpdates: clause.AssignmentColumns(columns)}).Create(&state).Error
}
