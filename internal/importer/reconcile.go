package importer

import "gorm.io/gorm"

// ReconcileExams removes absent exams only from sections whose exam fetch was
// complete. Unavailable semesters must remain outside this explicit scope.
func ReconcileExams(tx *gorm.DB, sectionIDs, currentJwIDs []int64) error {
	return deleteMissingRows[Exam](tx, sectionIDs, currentJwIDs)
}

// ReconcileScheduleGroups runs after schedule replacement so that stale groups
// no longer have referencing slots. Foreign keys remain the final safeguard.
func ReconcileScheduleGroups(tx *gorm.DB, sectionIDs, currentJwIDs []int64) error {
	return deleteMissingRows[ScheduleGroup](tx, sectionIDs, currentJwIDs)
}

// The complete upstream identity set stays in memory rather than becoming an
// unbounded NOT IN clause. Queries and deletes bind at most 1000 scope IDs.
func deleteMissingRows[T interface{ TableName() string }](tx *gorm.DB, sectionIDs, currentJwIDs []int64) error {
	keep := make(map[int64]bool, len(currentJwIDs))
	for _, id := range currentJwIDs {
		keep[id] = true
	}
	scope := uniqueIDs(sectionIDs)
	var model T
	for start := 0; start < len(scope); start += 1000 {
		var existing []struct {
			ID   int64 `gorm:"column:id"`
			JwID int64 `gorm:"column:jwId"`
		}
		if err := tx.Model(&model).Select("id", "jwId").Where(`"sectionId" IN ?`, scope[start:min(start+1000, len(scope))]).Find(&existing).Error; err != nil {
			return err
		}
		stale := make([]int64, 0, len(existing))
		for _, row := range existing {
			if !keep[row.JwID] {
				stale = append(stale, row.ID)
			}
		}
		for offset := 0; offset < len(stale); offset += 1000 {
			if err := tx.Where("id IN ?", stale[offset:min(offset+1000, len(stale))]).Delete(&model).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
