package importer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

type RoomReviewInput struct {
	Path     string
	Manifest snapshot.Manifest
}

type roomReviewSource struct {
	db       *snapshot.Database
	path     string
	file     os.FileInfo
	scope    Completeness
	snapshot ImportSnapshot
	stamp    time.Time
	semester int64
	retained []int64
}

func openRoomReviewSource(ctx context.Context, input RoomReviewInput, section int64) (_ *roomReviewSource, err error) {
	if err = input.Manifest.Validate(); err != nil {
		return nil, err
	}
	file, err := roomReviewFile(input.Path)
	if err != nil {
		return nil, err
	}
	if file.Size() != input.Manifest.Snapshot.Size {
		return nil, errors.New("snapshot size differs from manifest")
	}
	identity, err := snapshot.FileIdentity(ctx, input.Path)
	if err != nil {
		return nil, err
	}
	if identity != input.Manifest.Snapshot {
		return nil, errors.New("snapshot size or SHA-256 differs from manifest")
	}
	db, err := snapshot.OpenImmutableDatabase(input.Path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			db.Close()
		}
	}()
	meta, err := db.Metadata(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	stamp, err := ParseSnapshotTime(meta["generated_at"], now)
	if err != nil {
		return nil, err
	}
	published, err := ParseSnapshotTime(input.Manifest.GeneratedAt, now)
	if err != nil {
		return nil, err
	}
	if meta["schema_version"] != input.Manifest.Schema || !stamp.Equal(published) ||
		submillis(meta["generated_at"]) != submillis(input.Manifest.GeneratedAt) {
		return nil, errors.New("snapshot schema or generation differs from manifest")
	}
	scope, err := ValidateCompleteness(ctx, db, meta)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(scope.UnavailableCurriculumSemesterJwIDs, sortedSemesterIDs(input.Manifest.Availability.Curriculum)) ||
		!slices.Equal(scope.UnavailableExamSemesterJwIDs, sortedSemesterIDs(input.Manifest.Availability.Exams)) {
		return nil, errors.New("snapshot availability differs from manifest")
	}
	source := &roomReviewSource{
		db: db, path: input.Path, file: file, scope: scope, stamp: stamp,
		snapshot: ImportSnapshot{identity.SHA256, input.Manifest.Schema, input.Manifest.GeneratedAt},
	}
	if retained := meta["curriculum_retained_semester_ids"]; retained != "" {
		for part := range strings.SplitSeq(retained, ",") {
			id, err := metadataInteger(part, "curriculum_retained_semester_ids", true)
			if err != nil {
				return nil, err
			}
			source.retained = append(source.retained, id)
		}
	}
	if slices.Contains(scope.SectionJwIDs, section) {
		err = db.EachColumns(ctx, lessonSource, []string{"id", "semester_id"}, func(row snapshot.Row) error {
			if id, ok := strictRowInteger(row["id"]); ok && id == section {
				source.semester, _ = strictRowInteger(row["semester_id"])
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if !slices.Contains(scope.SectionSemesterJwIDs, source.semester) {
			return nil, errors.New("section did not resolve to a covered semester")
		}
	}
	return source, nil
}

func roomReviewFile(path string) (os.FileInfo, error) {
	file, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !file.Mode().IsRegular() {
		return nil, errors.New("snapshot must be a regular file")
	}
	for _, suffix := range []string{"-wal", "-journal", "-shm"} {
		if _, err := os.Lstat(path + suffix); !os.IsNotExist(err) {
			return nil, fmt.Errorf("snapshot must not have a SQLite sidecar (%s)", suffix)
		}
	}
	return file, nil
}

func (s *roomReviewSource) checkFile() error {
	current, err := roomReviewFile(s.path)
	if err != nil {
		return err
	}
	if !os.SameFile(s.file, current) || s.file.Size() != current.Size() || !s.file.ModTime().Equal(current.ModTime()) {
		return errors.New("snapshot file changed during review")
	}
	return nil
}

func sortedSemesterIDs(ids []int64) []int64 {
	values := slices.Clone(ids)
	slices.Sort(values)
	return values
}

func (s *roomReviewSource) coverage(term int64) string {
	if s.semester > 0 {
		term = s.semester
	}
	switch {
	case slices.Contains(s.scope.UnavailableCurriculumSemesterJwIDs, term):
		return "unavailable"
	case slices.Contains(s.retained, term):
		return "retained"
	case s.semester > 0:
		return "observed"
	default:
		return "section-missing"
	}
}

func (s *roomReviewSource) schedules(ctx context.Context, section int64) ([]ScheduleBuild, error) {
	selected := map[int64]bool{section: true}
	var slots []ScheduleBuild
	_, _, err := readSchedules(ctx, s.db, selected, snapshot.ScheduleScan{Section: section}, func(term int64, rows []ScheduleBuild) error {
		if term != s.semester {
			return errors.New("schedule outside its section semester")
		}
		slots = append(slots, rows...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	groups, err := LoadScheduleGroups(ctx, s.db, selected)
	if err != nil {
		return nil, err
	}
	known := make(map[int64]bool, len(groups))
	for _, group := range groups {
		known[group.JwID] = true
	}
	for _, slot := range slots {
		if !known[slot.GroupJwID] {
			return nil, fmt.Errorf("unresolved schedule group %d", slot.GroupJwID)
		}
	}
	return slots, nil
}

// The normal mapper accepts a room only when JW provides a name and code.
// Only inspect references after finding a candidate in the selected section.
func (s *roomReviewSource) knownRooms(ctx context.Context, ids map[int64]bool) (map[int64]bool, error) {
	known := make(map[int64]bool, len(ids))
	err := s.db.EachColumns(ctx, snapshot.ScheduleTable+"_room", []string{"id", "semester_id", "nameZh", "code", "virtual"}, func(row snapshot.Row) error {
		id, ok := integer(row["id"])
		semester, hasSemester := integer(row["semester_id"])
		if ok && ids[id] && hasSemester && semester == s.semester {
			if room := mapRoom(row, nil, nil); room != nil && !room.Virtual {
				known[id] = true
			}
		}
		return nil
	})
	return known, err
}
