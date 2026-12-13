package importer

import (
	"strings"

	"gorm.io/gorm"
)

type ProfileStats struct {
	Courses                  int `json:"courses"`
	Sections                 int `json:"sections"`
	CourseIdentityConflicts  int `json:"courseIdentityConflicts"`
	SectionIdentityConflicts int `json:"sectionIdentityConflicts"`
	CourseMissing            int `json:"courseMissing"`
	SectionMissing           int `json:"sectionMissing"`
}

// CourseAlias deliberately exposes only jwId to the importer role.
func FindOfficialCourseConflicts(tx *gorm.DB, profiles CatalogProfiles) (map[int64]bool, error) {
	conflicts := map[int64]bool{}
	for start := 0; start < len(profiles.Courses); start += 500 {
		batch := profiles.Courses[start:min(start+500, len(profiles.Courses))]
		ids, codes := []int64{}, []string{}
		for _, p := range batch {
			ids = append(ids, p.JwID)
			codes = append(codes, p.Code)
		}
		var aliases []int64
		if err := tx.Table("CourseAlias").Where(`"jwId" IN ?`, ids).Pluck("jwId", &aliases).Error; err != nil {
			return nil, err
		}
		for _, id := range aliases {
			conflicts[id] = true
		}
		var owners []Course
		if err := tx.Select("jwId", "code").Where("code IN ?", codes).Find(&owners).Error; err != nil {
			return nil, err
		}
		byCode := map[string]int64{}
		ambiguous := map[string]bool{}
		for _, c := range owners {
			if prior, seen := byCode[c.Code]; seen && prior != c.JwID {
				ambiguous[c.Code] = true
			}
			byCode[c.Code] = c.JwID
		}
		for _, p := range batch {
			if owner, exists := byCode[p.Code]; ambiguous[p.Code] || (exists && owner != p.JwID) {
				conflicts[p.JwID] = true
			}
		}
	}
	return conflicts, nil
}

type profileUpdate struct {
	id       int64
	document string
}

// Bounded CASE updates use the ORM's parameter binding and change only the JSON
// column. Missing targets are never inserted; identical documents avoid writes.
// Pass a concrete model so GORM does not try to infer a schema by formatting
// the entire update map, including every JSON document, as a diagnostic.
func updateProfiles(tx *gorm.DB, rows []profileUpdate) error {
	if len(rows) == 0 {
		return nil
	}
	var sql strings.Builder
	args, ids := []any{}, []int64{}
	sql.WriteString("CASE id")
	for _, row := range rows {
		sql.WriteString(" WHEN ? THEN ?::jsonb")
		args = append(args, row.id, row.document)
		ids = append(ids, row.id)
	}
	sql.WriteString(" END")
	value := gorm.Expr(sql.String(), args...)
	return tx.Where("id IN ?", ids).Where(`"officialProfile" IS DISTINCT FROM ?`, value).Update("officialProfile", value).Error
}

func UpsertOfficialProfiles(tx *gorm.DB, profiles CatalogProfiles, conflicts map[int64]bool) (ProfileStats, error) {
	stats := ProfileStats{CourseIdentityConflicts: profiles.CourseIdentityConflicts + len(conflicts), SectionIdentityConflicts: profiles.SectionIdentityConflicts}
	for start := 0; start < len(profiles.Courses); start += 250 {
		batch := profiles.Courses[start:min(start+250, len(profiles.Courses))]
		ids := []int64{}
		for _, p := range batch {
			if !conflicts[p.JwID] {
				ids = append(ids, p.JwID)
			}
		}
		if len(ids) == 0 {
			continue
		}
		var courses []Course
		if err := tx.Select("id", "jwId").Where(`"jwId" IN ?`, ids).Find(&courses).Error; err != nil {
			return stats, err
		}
		byID := map[int64]int64{}
		for _, row := range courses {
			byID[row.JwID] = row.ID
		}
		updates := []profileUpdate{}
		for _, p := range batch {
			if conflicts[p.JwID] {
				continue
			}
			if id, exists := byID[p.JwID]; exists {
				document, err := p.PayloadJSON()
				if err != nil {
					return stats, err
				}
				updates = append(updates, profileUpdate{id, document})
				stats.Courses++
			} else {
				stats.CourseMissing++
			}
		}
		if err := updateProfiles(tx.Model(&Course{}), updates); err != nil {
			return stats, err
		}
	}
	for start := 0; start < len(profiles.Sections); start += 250 {
		batch := profiles.Sections[start:min(start+250, len(profiles.Sections))]
		ids, courseIDs, semesterIDs := []int64{}, []int64{}, []int64{}
		for _, p := range batch {
			ids = append(ids, p.JwID)
			courseIDs = append(courseIDs, p.CourseJwID)
			semesterIDs = append(semesterIDs, p.SemesterJwID)
		}
		var sections []Section
		if err := tx.Select("id", "jwId", "courseId", "semesterId").Where(`"jwId" IN ?`, ids).Find(&sections).Error; err != nil {
			return stats, err
		}
		var courses []Course
		if err := tx.Select("id", "jwId").Where(`"jwId" IN ?`, courseIDs).Find(&courses).Error; err != nil {
			return stats, err
		}
		var semesters []Semester
		if err := tx.Select("id", "jwId").Where(`"jwId" IN ?`, semesterIDs).Find(&semesters).Error; err != nil {
			return stats, err
		}
		bySection, byCourse, bySemester := map[int64]Section{}, map[int64]int64{}, map[int64]int64{}
		for _, row := range sections {
			bySection[row.JwID] = row
		}
		for _, row := range courses {
			byCourse[row.JwID] = row.ID
		}
		for _, row := range semesters {
			bySemester[row.JwID] = row.ID
		}
		updates := []profileUpdate{}
		for _, p := range batch {
			row, exists := bySection[p.JwID]
			if !exists {
				stats.SectionMissing++
				continue
			}
			if row.CourseID != byCourse[p.CourseJwID] || row.SemesterID == nil || bySemester[p.SemesterJwID] == 0 || *row.SemesterID != bySemester[p.SemesterJwID] {
				stats.SectionIdentityConflicts++
				continue
			}
			document, err := p.PayloadJSON()
			if err != nil {
				return stats, err
			}
			updates = append(updates, profileUpdate{row.ID, document})
			stats.Sections++
		}
		if err := updateProfiles(tx.Model(&Section{}), updates); err != nil {
			return stats, err
		}
	}
	return stats, nil
}
