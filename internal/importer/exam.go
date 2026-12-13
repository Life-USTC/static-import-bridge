package importer

import (
	"context"
	"fmt"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

type ExamMonitor struct {
	JwID   int64   `json:"jwId"`
	NameCN *string `json:"nameCn"`
	NameEN *string `json:"nameEn"`
}
type Exam struct {
	ID              int64         `gorm:"column:id;primaryKey"`
	JwID            int64         `gorm:"column:jwId"`
	ExamType        *int64        `gorm:"column:examType"`
	StartTime       *int64        `gorm:"column:startTime"`
	EndTime         *int64        `gorm:"column:endTime"`
	ExamDate        *time.Time    `gorm:"column:examDate"`
	ExamTakeCount   *int64        `gorm:"column:examTakeCount"`
	ExamMode        *string       `gorm:"column:examMode"`
	Grades          *string       `gorm:"column:grades"`
	AdminClassNames *string       `gorm:"column:adminClassNames"`
	Monitors        []ExamMonitor `gorm:"column:monitors;serializer:json"`
	ExamBatchID     *int64        `gorm:"column:examBatchId"`
	SectionID       int64         `gorm:"column:sectionId"`
}

func (Exam) TableName() string { return "Exam" }

type ExamRoom struct {
	ID     int64  `gorm:"column:id;primaryKey"`
	Room   string `gorm:"column:room"`
	Count  int64  `gorm:"column:count"`
	ExamID int64  `gorm:"column:examId"`
}

func (ExamRoom) TableName() string { return "ExamRoom" }

type ExamBuild struct {
	Exam
	SectionJwID   int64
	ExamBatchJwID *int64
	Rooms         []ExamRoom
}

func MapExam(row, lesson, batch snapshot.Row, rooms, monitors []snapshot.Row) (*ExamBuild, error) {
	id, ok := integer(row["id"])
	section, hasSection := integer(lesson["id"])
	if !ok || !hasSection {
		return nil, nil
	}
	item := Exam{JwID: id, ExamType: intPointer(row["examType"]), StartTime: intPointer(row["startTime"]), EndTime: intPointer(row["endTime"]), ExamDate: date(row["examDate"]), ExamTakeCount: intPointer(row["examTakeCount"]), ExamMode: optionalText(row["examMode"]), Grades: optionalText(row["grades"]), AdminClassNames: optionalText(row["adminclasseNames"]), Monitors: []ExamMonitor{}}
	if item.ExamDate != nil {
		utc := item.ExamDate.UTC()
		item.ExamDate = &utc
	}
	for _, monitor := range monitors {
		jw, ok := integer(monitor["id"])
		if !ok {
			return nil, fmt.Errorf("exam %d monitor has no upstream identity", id)
		}
		item.Monitors = append(item.Monitors, ExamMonitor{jw, optionalText(monitor["cn"]), optionalText(monitor["en"])})
	}
	result := ExamBuild{Exam: item, SectionJwID: section, ExamBatchJwID: intPointer(batch["id"]), Rooms: []ExamRoom{}}
	// Deduplicate before replacing a missing headcount with zero. Counts are
	// part of room identity and the first source position determines order.
	type roomKey struct {
		name     string
		count    int64
		hasCount bool
	}
	seen := make(map[roomKey]bool, len(rooms))
	for _, row := range rooms {
		room := text(row["room"])
		if room == "" {
			continue
		}
		count, hasCount := integer(row["count"])
		key := roomKey{room, count, hasCount}
		if seen[key] {
			continue
		}
		seen[key] = true
		result.Rooms = append(result.Rooms, ExamRoom{Room: room, Count: count})
	}
	return &result, nil
}
func LoadExams(ctx context.Context, source *snapshot.Database, imported map[int64]bool) ([]ExamBuild, error) {
	groups := map[string]map[int64][]snapshot.Row{}
	for _, suffix := range []string{"lesson", "examBatch", "examRooms", "monitors"} {
		rows, err := groupedRows(ctx, source, "catalog_teach_exam_list_"+suffix)
		if err != nil {
			return nil, err
		}
		groups[suffix] = rows
	}
	result := []ExamBuild{}
	err := source.Each(ctx, "catalog_teach_exam_list", func(row snapshot.Row) error {
		parent, ok := integer(row["store_id"])
		if !ok {
			return nil
		}
		lesson := firstRow(groups["lesson"][parent])
		section, ok := integer(lesson["id"])
		if !ok || !imported[section] {
			return nil
		}
		exam, err := MapExam(row, lesson, firstRow(groups["examBatch"][parent]), groups["examRooms"][parent], groups["monitors"][parent])
		if err != nil {
			return err
		}
		if exam == nil {
			return fmt.Errorf("exam for section %d has no upstream identity", section)
		}
		result = append(result, *exam)
		return nil
	})
	return result, err
}
func UpsertExams(tx *gorm.DB, builds []ExamBuild, sections, batches map[int64]int64) (map[int64]int64, error) {
	rows := make([]Exam, 0, len(builds))
	for _, build := range builds {
		row := build.Exam
		id, ok := sections[build.SectionJwID]
		if !ok {
			return nil, fmt.Errorf("unresolved section %d for exam", build.SectionJwID)
		}
		row.SectionID = id
		var err error
		row.ExamBatchID, err = referenceID(batches, build.ExamBatchJwID, "exam batch")
		if err != nil {
			return nil, err
		}
		if row.Monitors == nil {
			row.Monitors = []ExamMonitor{}
		}
		rows = append(rows, row)
	}
	return upsertJWRows(tx, rows, "Exam", []string{"examType", "startTime", "endTime", "examDate", "examTakeCount", "examMode", "grades", "adminClassNames", "monitors", "examBatchId", "sectionId"}, func(row Exam) int64 { return row.JwID })
}

// The caller's import transaction owns replacement and rollback of room rows.
func WriteExamRooms(tx *gorm.DB, builds []ExamBuild, exams map[int64]int64) error {
	ids := make([]int64, 0, len(builds))
	rows := []ExamRoom{}
	for _, build := range builds {
		id, ok := exams[build.JwID]
		if !ok {
			return fmt.Errorf("unresolved exam %d for rooms", build.JwID)
		}
		ids = append(ids, id)
		for _, room := range build.Rooms {
			room.ID = 0
			room.ExamID = id
			rows = append(rows, room)
		}
	}
	for start := 0; start < len(ids); start += 1000 {
		if err := tx.Where(`"examId" IN ?`, ids[start:min(start+1000, len(ids))]).Delete(&ExamRoom{}).Error; err != nil {
			return err
		}
	}
	if len(rows) > 0 {
		return tx.CreateInBatches(&rows, 500).Error
	}
	return nil
}
