package importer

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

const lessonSource = "catalog_teach_lesson_list_for_teach"
const examSource = "catalog_teach_exam_list"
const scheduleSource = "jw_ws_schedule_table_datum"
const maxSafeInteger = int64(9007199254740991)

var positiveInteger = regexp.MustCompile(`^[1-9][0-9]*$`)
var nonnegativeInteger = regexp.MustCompile(`^[0-9]+$`)
var signedInteger = regexp.MustCompile(`^-?[0-9]+$`)
var snapshotTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$`)

func ParseSnapshotTime(value string, now time.Time) (time.Time, error) {
	if !snapshotTimestamp.MatchString(value) {
		return time.Time{}, fmt.Errorf("snapshot generated_at must be RFC3339")
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, err
	}
	parsed = parsed.UTC().Truncate(time.Millisecond)
	if parsed.After(now.Truncate(time.Millisecond).Add(15 * time.Minute)) {
		return time.Time{}, fmt.Errorf("snapshot generated_at is too far in the future")
	}
	return parsed.UTC().Truncate(time.Millisecond), nil
}
func metadataInteger(value, name string, positive bool) (int64, error) {
	pattern := nonnegativeInteger
	if positive {
		pattern = positiveInteger
	}
	if !pattern.MatchString(value) {
		return 0, fmt.Errorf("invalid snapshot metadata %s", name)
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n > maxSafeInteger {
		return 0, fmt.Errorf("unsafe snapshot integer %s", name)
	}
	return n, nil
}
func strictRowInteger(value any) (int64, bool) {
	switch n := value.(type) {
	case int64:
		return n, true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n >= math.MaxInt64 || n < math.MinInt64 {
			return 0, false
		}
		return int64(n), true
	}
	normalized := text(value)
	if !signedInteger.MatchString(normalized) {
		return 0, false
	}
	n, err := strconv.ParseInt(normalized, 10, 64)
	return n, err == nil && n >= -maxSafeInteger && n <= maxSafeInteger
}
func fetchBoolean(value any) *bool {
	switch v := value.(type) {
	case bool:
		return &v
	case int64:
		if v == 0 || v == 1 {
			b := v == 1
			return &b
		}
	case float64:
		if v == 0 || v == 1 {
			b := v == 1
			return &b
		}
	case string:
		if v == "1" || v == "0" {
			b := v == "1"
			return &b
		}
	}
	switch strings.ToLower(text(value)) {
	case "true":
		b := true
		return &b
	case "false":
		b := false
		return &b
	}
	return nil
}

type Completeness struct {
	CatalogMinSemester                 int64
	SectionJwIDs                       []int64
	SectionSemesterJwIDs               []int64
	ExamSemesterJwIDs                  []int64
	UnavailableExamSemesterJwIDs       []int64
	UnavailableCurriculumSemesterJwIDs []int64
}
type semesterFetchState struct {
	lessons, exams, examFailures, curriculumFailures int64
	chunks                                           []int64
	lessonCount                                      int64
}

func ValidateCompleteness(ctx context.Context, source *snapshot.Database, metadata map[string]string) (Completeness, error) {
	var result Completeness
	min, err := metadataInteger(metadata["catalog_lesson_min_semester_id"], "catalog_lesson_min_semester_id", true)
	if err != nil {
		return result, err
	}
	examMin, err := metadataInteger(metadata["catalog_exam_min_semester_id"], "catalog_exam_min_semester_id", true)
	if err != nil {
		return result, err
	}
	chunkSize, err := metadataInteger(metadata["jw_schedule_chunk_size"], "jw_schedule_chunk_size", true)
	if err != nil {
		return result, err
	}
	result.CatalogMinSemester = min
	semesters := map[int64]*semesterFetchState{}
	err = source.EachColumns(ctx, "catalog_teach_semester_list", []string{"id"}, func(row snapshot.Row) error {
		if id, ok := strictRowInteger(row["id"]); ok && id >= min {
			semesters[id] = &semesterFetchState{}
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	unavailable := func(key string) (map[int64]bool, error) {
		ids := map[int64]bool{}
		if metadata[key] == "" {
			return ids, nil
		}
		for _, value := range strings.Split(metadata[key], ",") {
			id, err := metadataInteger(value, key, true)
			if err != nil {
				return nil, err
			}
			if semesters[id] == nil || ids[id] {
				return nil, fmt.Errorf("invalid unavailable semester %d for %s", id, key)
			}
			ids[id] = true
		}
		return ids, nil
	}
	noExams, err := unavailable("catalog_exam_unavailable_semester_ids")
	if err != nil {
		return result, err
	}
	noCurriculum, err := unavailable("curriculum_unavailable_semester_ids")
	if err != nil {
		return result, err
	}
	sections := map[int64]bool{}
	err = source.EachColumns(ctx, lessonSource, []string{"semester_id", "id"}, func(row snapshot.Row) error {
		semester, ok := strictRowInteger(row["semester_id"])
		state := semesters[semester]
		if !ok || state == nil {
			return nil
		}
		id, ok := strictRowInteger(row["id"])
		if !ok {
			return fmt.Errorf("invalid section identity in semester %d", semester)
		}
		if sections[id] {
			return fmt.Errorf("duplicate section identity %d", id)
		}
		sections[id] = true
		state.lessonCount++
		return nil
	})
	if err != nil {
		return result, err
	}
	err = source.EachColumns(ctx, "upstream_fetches", []string{"source", "context", "ok"}, func(row snapshot.Row) error {
		sourceName := text(row["source"])
		if sourceName != lessonSource && sourceName != examSource && sourceName != scheduleSource {
			return nil
		}
		contextText := text(row["context"])
		if contextText == "" {
			return fmt.Errorf("fetch %s has no context", sourceName)
		}
		// Match URLSearchParams' first-value semantics even when an earlier value
		// has invalid escaping or a semicolon. ParseQuery would discard it and
		// could accept a later duplicate instead of rejecting malformed scope.
		query := map[string]string{}
		for _, pair := range strings.Split(strings.TrimPrefix(contextText, "?"), "&") {
			key, value, _ := strings.Cut(pair, "=")
			key, err := url.QueryUnescape(key)
			if err != nil {
				continue
			}
			if _, exists := query[key]; exists {
				continue
			}
			decoded, err := url.QueryUnescape(value)
			if err != nil {
				decoded = value
			}
			query[key] = decoded
		}
		contextInt := func(name string) (int64, error) {
			value := query[name]
			if !nonnegativeInteger.MatchString(value) {
				return 0, fmt.Errorf("invalid fetch context %s", name)
			}
			n, err := strconv.ParseInt(value, 10, 64)
			return n, err
		}
		semester, err := contextInt("semester_id")
		if err != nil {
			return err
		}
		state := semesters[semester]
		if state == nil {
			return nil
		}
		success := fetchBoolean(row["ok"])
		if success != nil && !*success {
			if sourceName != examSource && noCurriculum[semester] {
				state.curriculumFailures++
				return nil
			}
			if sourceName == examSource && noExams[semester] {
				state.examFailures++
				return nil
			}
		}
		if success == nil || !*success {
			return fmt.Errorf("failed %s fetch for semester %d", sourceName, semester)
		}
		switch sourceName {
		case lessonSource:
			state.lessons++
		case examSource:
			state.exams++
		default:
			chunk, err := contextInt("chunk_index")
			if err != nil {
				return err
			}
			state.chunks = append(state.chunks, chunk)
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	for _, semester := range sortedKeys(semesters) {
		state := semesters[semester]
		if noExams[semester] && (state.examFailures == 0 || state.exams != 0) {
			return result, fmt.Errorf("contradictory unavailable exam semester %d", semester)
		}
		if noCurriculum[semester] {
			if state.curriculumFailures == 0 || state.lessons != 0 || len(state.chunks) != 0 || state.lessonCount != 0 {
				return result, fmt.Errorf("partial data in unavailable curriculum semester %d", semester)
			}
			continue
		}
		if state.lessons == 0 {
			return result, fmt.Errorf("semester %d has no successful catalog fetch", semester)
		}
		if !noExams[semester] && semester >= examMin && state.exams == 0 {
			return result, fmt.Errorf("semester %d has no successful exam fetch", semester)
		}
		expected := state.lessonCount / chunkSize
		if state.lessonCount%chunkSize != 0 {
			expected++
		}
		key := fmt.Sprintf("jw_schedule_expected_chunk_count_%d", semester)
		if value, exists := metadata[key]; exists {
			recorded, err := metadataInteger(value, key, false)
			if err != nil {
				return result, err
			}
			if recorded != expected {
				return result, fmt.Errorf("contradictory expected chunk metadata for %d", semester)
			}
		}
		slices.Sort(state.chunks)
		if int64(len(state.chunks)) != expected {
			return result, fmt.Errorf("incomplete JW chunks for %d", semester)
		}
		for index, chunk := range state.chunks {
			if chunk != int64(index) {
				return result, fmt.Errorf("missing or duplicate JW chunk for %d", semester)
			}
		}
		result.SectionSemesterJwIDs = append(result.SectionSemesterJwIDs, semester)
		if state.exams > 0 {
			result.ExamSemesterJwIDs = append(result.ExamSemesterJwIDs, semester)
		}
	}
	result.SectionJwIDs = sortedKeys(sections)
	result.UnavailableExamSemesterJwIDs = sortedKeys(noExams)
	result.UnavailableCurriculumSemesterJwIDs = sortedKeys(noCurriculum)
	return result, nil
}
func ValidateMappedSections(expected []int64, mapped []SectionBuild) error {
	want := map[int64]bool{}
	for _, id := range expected {
		want[id] = true
	}
	seen := map[int64]bool{}
	for _, section := range mapped {
		if !want[section.JwID] || seen[section.JwID] {
			return fmt.Errorf("unexpected or duplicate mapped section %d", section.JwID)
		}
		seen[section.JwID] = true
	}
	if len(seen) != len(want) {
		return fmt.Errorf("section mapping omitted source identities")
	}
	return nil
}
