package importer

import (
	"crypto/rand"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

type PresenceCounts struct {
	Active  int `json:"active"`
	Retired int `json:"retired"`
	Total   int `json:"total"`
}
type PresenceStats struct {
	Status              string         `json:"status"`
	ScopeSemesterCount  int            `json:"scopeSemesterCount"`
	SeenSectionCount    int            `json:"seenSectionCount"`
	MissingSectionCount int            `json:"missingSectionCount"`
	DeactivatedCount    int            `json:"deactivatedCount"`
	ReactivatedCount    int            `json:"reactivatedCount"`
	Before              PresenceCounts `json:"before"`
	After               PresenceCounts `json:"after"`
}
type PresenceInput struct {
	ObservedAt                    time.Time
	SemesterIDs, SeenSectionJwIDs []int64
	SnapshotSHA256                string
}
type sectionPresence struct {
	ID        int64      `gorm:"column:id"`
	JwID      int64      `gorm:"column:jwId"`
	RetiredAt *time.Time `gorm:"column:retiredAt"`
}
type lifecycleAudit struct {
	ID         string         `gorm:"column:id;primaryKey"`
	Action     string         `gorm:"column:action"`
	Outcome    string         `gorm:"column:outcome"`
	Channel    string         `gorm:"column:channel"`
	TargetID   string         `gorm:"column:targetId"`
	TargetType string         `gorm:"column:targetType"`
	Metadata   map[string]any `gorm:"column:metadata;serializer:json"`
	CreatedAt  time.Time      `gorm:"column:createdAt"`
}

func (lifecycleAudit) TableName() string { return "AuditLog" }
func uniqueIDs(ids []int64) []int64 {
	result := append([]int64(nil), ids...)
	slices.Sort(result)
	return slices.Compact(result)
}
func presenceCounts(active, retired int) PresenceCounts {
	return PresenceCounts{active, retired, active + retired}
}
func lockSectionLifecycle(tx *gorm.DB, ids []int64) error {
	for start := 0; start < len(ids); start += 1000 {
		batch := ids[start:min(start+1000, len(ids))]
		holders := make([]string, len(batch))
		args := make([]any, 0, len(batch)+1)
		for i, id := range batch {
			holders[i] = "(?::integer)"
			args = append(args, id)
		}
		args = append(args, "life-ustc-section-lifecycle")
		// This matches Server's ordered per-section advisory namespace and remains
		// inside the caller's transaction; IDs are bound, never interpolated.
		query := `WITH lock_ids AS MATERIALIZED (SELECT column1::integer AS id FROM (VALUES ` + strings.Join(holders, ",") + `) AS ids ORDER BY id) SELECT pg_advisory_xact_lock(hashtext(?), id)::text AS acquired FROM lock_ids ORDER BY id`
		var acquired []struct{ Acquired string }
		if err := tx.Raw(query, args...).Scan(&acquired).Error; err != nil {
			return err
		}
	}
	return nil
}
func ReconcileSectionPresence(tx *gorm.DB, input PresenceInput) (PresenceStats, error) {
	input.ObservedAt = input.ObservedAt.UTC().Truncate(time.Millisecond)
	stats := PresenceStats{Status: "applied"}
	scope := uniqueIDs(input.SemesterIDs)
	seenIDs := uniqueIDs(input.SeenSectionJwIDs)
	if len(scope) == 0 {
		return stats, nil
	}
	if len(seenIDs) == 0 {
		return stats, fmt.Errorf("refusing section deactivation with empty source identities")
	}
	seen := map[int64]bool{}
	for _, id := range seenIDs {
		seen[id] = true
	}
	active, retired := 0, 0
	changes := []int64{}
	for start := 0; start < len(scope); start += 1000 {
		var rows []sectionPresence
		if err := tx.Table("Section").Select("id", "jwId", "retiredAt").Where(`"semesterId" IN ?`, scope[start:min(start+1000, len(scope))]).Find(&rows).Error; err != nil {
			return stats, err
		}
		for _, row := range rows {
			if row.RetiredAt == nil {
				active++
			} else {
				retired++
			}
			if (seen[row.JwID] && row.RetiredAt != nil) || (!seen[row.JwID] && row.RetiredAt == nil) {
				changes = append(changes, row.ID)
			}
		}
	}
	changes = uniqueIDs(changes)
	if err := lockSectionLifecycle(tx, changes); err != nil {
		return stats, err
	}
	reactivate, missing := []sectionPresence{}, []sectionPresence{}
	for start := 0; start < len(changes); start += 1000 {
		var rows []sectionPresence
		if err := tx.Table("Section").Select("id", "jwId", "retiredAt").Where("id IN ?", changes[start:min(start+1000, len(changes))]).Find(&rows).Error; err != nil {
			return stats, err
		}
		for _, row := range rows {
			if seen[row.JwID] && row.RetiredAt != nil {
				reactivate = append(reactivate, row)
			} else if !seen[row.JwID] && row.RetiredAt == nil {
				missing = append(missing, row)
			}
		}
	}
	for _, action := range []struct {
		rows []sectionPresence
		at   *time.Time
	}{{reactivate, nil}, {missing, &input.ObservedAt}} {
		for start := 0; start < len(action.rows); start += 1000 {
			ids := []int64{}
			for _, row := range action.rows[start:min(start+1000, len(action.rows))] {
				ids = append(ids, row.ID)
			}
			if err := tx.Table("Section").Where("id IN ?", ids).Update("retiredAt", action.at).Error; err != nil {
				return stats, err
			}
		}
	}
	audits := make([]lifecycleAudit, 0, len(changes))
	observed := input.ObservedAt.UTC().Format("2006-01-02T15:04:05.000Z")
	for _, action := range []struct {
		rows []sectionPresence
		name string
	}{{reactivate, "section_reactivate"}, {missing, "section_retire"}} {
		for _, row := range action.rows {
			metadata := map[string]any{"jwId": row.JwID, "observedAt": observed, "snapshotSha256": input.SnapshotSHA256, "source": "static-loader"}
			if action.name == "section_reactivate" {
				metadata["previousRetiredAt"] = row.RetiredAt.UTC().Format("2006-01-02T15:04:05.000Z")
			}
			// Audit IDs are opaque TEXT; crypto/rand supplies collision-resistant IDs
			// independently of the application ID generator.
			audits = append(audits, lifecycleAudit{ID: rand.Text(), Action: action.name, Outcome: "success", Channel: "web", TargetID: strconv.FormatInt(row.ID, 10), TargetType: "section", Metadata: metadata, CreatedAt: time.Now().UTC()})
		}
	}
	if len(audits) > 0 {
		if err := tx.CreateInBatches(&audits, 500).Error; err != nil {
			return stats, err
		}
	}
	stats.ScopeSemesterCount = len(scope)
	stats.SeenSectionCount = len(seenIDs)
	stats.MissingSectionCount = len(missing)
	stats.DeactivatedCount = len(missing)
	stats.ReactivatedCount = len(reactivate)
	stats.Before = presenceCounts(active, retired)
	stats.After = presenceCounts(active+len(reactivate)-len(missing), retired-len(reactivate)+len(missing))
	return stats, nil
}
