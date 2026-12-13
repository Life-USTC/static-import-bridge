package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

const substitutionTable = "catalog_teach_course_substitute_pool_list"
const directoryPrefix = "catalog_teach_course_group_"
const catalogPaths = "catalog_teach_course_groups"
const programTree = "catalog_teach_program_tree"
const programPlans = "catalog_teach_program_info"
const programModules = "catalog_teach_course_module_info"
const programMemberships = "catalog_teach_program_courses"

type CatalogRecord struct {
	Source      string          `gorm:"column:source;primaryKey" json:"source"`
	Key         string          `gorm:"column:key;primaryKey" json:"key"`
	Payload     json.RawMessage `gorm:"column:payload;serializer:json" json:"payload"`
	CourseCodes TextArray       `gorm:"column:courseCodes;type:text[]" json:"courseCodes"`
}

func (CatalogRecord) TableName() string { return "OfficialCatalogRecord" }

type CatalogDirectory struct {
	Records                  []CatalogRecord
	GroupPaths, GroupMembers int64
}
type RelatedCatalog struct {
	// No rows or receipt means unavailable. Preserve that database source.
	// A non-nil empty slice is a declared empty source, rejected before replacement.
	Rules, Programs  []CatalogRecord
	Directory        *CatalogDirectory
	previousPrograms *programReceipt
}

func catalogDocument(value any) (any, error) {
	text, ok := value.(string)
	if !ok {
		return nil, fmt.Errorf("official catalog document is missing")
	}
	parsed, err := parseOrderedJSON(text)
	if err != nil {
		return nil, err
	}
	switch parsed.(type) {
	case profileObject, []any:
		return parsed, nil
	}
	return nil, fmt.Errorf("official catalog document must be an object or array")
}
func catalogSchoolID(value any) (string, error) {
	var id int64
	switch n := value.(type) {
	case int64:
		id = n
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n > float64(maxSafeInteger) || n != math.Trunc(n) {
			return "", fmt.Errorf("invalid official school identity")
		}
		id = int64(n)
	default:
		return "", fmt.Errorf("invalid official school identity")
	}
	if id <= 0 || id > maxSafeInteger {
		return "", fmt.Errorf("invalid official school identity")
	}
	return strconv.FormatInt(id, 10), nil
}
func catalogCourseCode(value any) (string, error) {
	code, ok := value.(string)
	if !ok || code == "" || strings.TrimSpace(code) != code {
		return "", fmt.Errorf("invalid official course code")
	}
	return code, nil
}
func catalogRecord(source, key string, payload any, codes []string) (CatalogRecord, error) {
	encoded, err := encodeProfileJSON(payload)
	if err != nil {
		return CatalogRecord{}, err
	}
	codes = append([]string{}, codes...)
	slices.SortFunc(codes, func(a, b string) int { return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b))) })
	codes = slices.Compact(codes)
	return CatalogRecord{Source: source, Key: key, Payload: json.RawMessage(encoded), CourseCodes: codes}, nil
}
func catalogAvailable(ctx context.Context, source *snapshot.Database, metadata map[string]string, tables []string) (bool, error) {
	for _, table := range tables {
		exists, err := source.HasTable(ctx, table)
		if err != nil {
			return false, err
		}
		if _, declared := metadata[table+"_count"]; !exists || !declared {
			return false, nil
		}
	}
	for _, table := range tables {
		recorded, err := metadataInteger(metadata[table+"_count"], table+"_count", false)
		if err != nil {
			return false, err
		}
		actual, err := source.RowCount(ctx, table)
		if err != nil {
			return false, err
		}
		if recorded != actual {
			return false, fmt.Errorf("official catalog %s count differs from metadata", table)
		}
	}
	return true, nil
}
func loadSubstitutions(ctx context.Context, source *snapshot.Database) ([]CatalogRecord, error) {
	result := []CatalogRecord{}
	err := source.Each(ctx, substitutionTable, func(row snapshot.Row) error {
		key, err := catalogSchoolID(row["id"])
		if err != nil {
			return err
		}
		document, err := catalogDocument(row["payload_json"])
		if err != nil {
			return err
		}
		payload, _ := document.(profileObject)
		original, hasOriginal := payload.get("originalCourses").([]any)
		substitute, hasSubstitute := payload.get("substituteCourses").([]any)
		if catalogValueString(payload.get("id")) != key || !hasOriginal || !hasSubstitute || len(original) == 0 || len(substitute) == 0 {
			return fmt.Errorf("invalid substitution %s", key)
		}
		codes := []string{}
		for _, list := range [][]any{original, substitute} {
			for _, item := range list {
				course, _ := item.(profileObject)
				code, err := catalogCourseCode(course.get("code"))
				if err != nil {
					return err
				}
				codes = append(codes, code)
			}
		}
		record, err := catalogRecord("substitution", key, payload, codes)
		if err != nil {
			return err
		}
		result = append(result, record)
		return nil
	})
	return result, err
}
func catalogValueString(value any) string {
	if value == nil {
		return "null"
	}
	switch v := value.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case profileObject:
		return "[object Object]"
	}
	return fmt.Sprint(value)
}
func catalogRowString(row snapshot.Row, key string) string {
	value, exists := row[key]
	if !exists {
		return "undefined"
	}
	return catalogValueString(value)
}
func catalogRowNumber(row snapshot.Row, key string) any {
	value, exists := row[key]
	if !exists {
		return nil
	}
	if value == nil {
		return float64(0)
	}
	var number float64
	switch n := value.(type) {
	case int64:
		number = float64(n)
	case float64:
		number = n
	case string:
		n = strings.TrimSpace(n)
		if n == "" {
			return float64(0)
		}
		var err error
		if len(n) > 2 && (strings.EqualFold(n[:2], "0x") || strings.EqualFold(n[:2], "0b") || strings.EqualFold(n[:2], "0o")) {
			parsed, parseErr := strconv.ParseUint(n, 0, 64)
			number, err = float64(parsed), parseErr
		} else {
			number, err = strconv.ParseFloat(n, 64)
		}
		if err != nil {
			return nil
		}
	default:
		return nil
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return nil
	}
	return number
}
func catalogDirectoryKey(row snapshot.Row) string {
	return catalogRowString(row, "source_kind") + "/" + catalogRowString(row, "source_id")
}
func loadCatalogDirectory(ctx context.Context, source *snapshot.Database) (*CatalogDirectory, error) {
	groups := map[string]map[string][]snapshot.Row{}
	for _, table := range []string{directoryPrefix + "entries", directoryPrefix + "members", catalogPaths} {
		rows := map[string][]snapshot.Row{}
		if err := source.Each(ctx, table, func(row snapshot.Row) error {
			key := catalogDirectoryKey(row)
			rows[key] = append(rows[key], row)
			return nil
		}); err != nil {
			return nil, err
		}
		groups[table] = rows
	}
	result := &CatalogDirectory{Records: []CatalogRecord{}}
	keys := map[string]bool{}
	err := source.Each(ctx, directoryPrefix+"endpoints", func(row snapshot.Row) error {
		key := catalogDirectoryKey(row)
		keys[key] = true
		entries := groups[directoryPrefix+"entries"][key]
		if len(entries) == 0 {
			return fmt.Errorf("directory source %s lacks routes", key)
		}
		codes := []string{}
		for _, member := range groups[directoryPrefix+"members"][key] {
			code, err := catalogCourseCode(member["course_code"])
			if err != nil {
				return err
			}
			codes = append(codes, code)
		}
		paths, routes := []any{}, []any{}
		for _, path := range groups[catalogPaths][key] {
			payload, err := catalogDocument(path["group_path_json"])
			if err != nil {
				return err
			}
			paths = append(paths, profileObject{{"path", payload}, {"position", catalogRowNumber(path, "group_position")}, {"displayLabelCn", catalogRowString(path, "display_label_cn")}})
		}
		for _, route := range entries {
			routes = append(routes, profileObject{{"key", catalogRowString(route, "route_key")}, {"routePosition", catalogRowNumber(route, "route_position")}, {"sourcePosition", catalogRowNumber(route, "source_position")}, {"nameCn", catalogRowString(route, "name_cn")}, {"nameEn", catalogRowString(route, "name_en")}})
		}
		payload, err := catalogDocument(row["payload_json"])
		if err != nil {
			return err
		}
		record, err := catalogRecord("directory", key, profileObject{{"groups", payload}, {"paths", paths}, {"routes", routes}}, codes)
		if err != nil {
			return err
		}
		result.Records = append(result.Records, record)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, grouped := range groups {
		for key := range grouped {
			if !keys[key] {
				return nil, fmt.Errorf("directory rows lack endpoint %s", key)
			}
		}
	}
	result.GroupPaths, err = source.RowCount(ctx, catalogPaths)
	if err != nil {
		return nil, err
	}
	result.GroupMembers, err = source.RowCount(ctx, directoryPrefix+"members")
	return result, err
}
func loadCatalogPrograms(ctx context.Context, source *snapshot.Database) ([]CatalogRecord, error) {
	result := []CatalogRecord{}
	count, err := source.RowCount(ctx, programTree)
	if err != nil {
		return nil, err
	}
	if count != 1 {
		return nil, fmt.Errorf("invalid study plan tree")
	}
	count, err = source.RowCount(ctx, programPlans)
	if err != nil {
		return nil, err
	}
	if count == 0 {
		return nil, fmt.Errorf("empty study plan index")
	}
	err = source.Each(ctx, programTree, func(row snapshot.Row) error {
		id, err := catalogSchoolID(row["id"])
		if err != nil || id != "1" {
			return fmt.Errorf("invalid study plan tree identity")
		}
		payload, err := catalogDocument(row["payload_json"])
		if err != nil {
			return err
		}
		record, err := catalogRecord("program", "tree", payload, nil)
		if err != nil {
			return err
		}
		result = append(result, record)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = source.Each(ctx, programPlans, func(row snapshot.Row) error {
		id, err := catalogSchoolID(row["program_id"])
		if err != nil {
			return err
		}
		summary, err := catalogDocument(row["summary_json"])
		if err != nil {
			return err
		}
		detail, err := catalogDocument(row["payload_json"])
		if err != nil {
			return err
		}
		record, err := catalogRecord("program", "plan/"+id, profileObject{{"summary", summary}, {"detail", detail}}, nil)
		if err != nil {
			return err
		}
		result = append(result, record)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = source.Each(ctx, programModules, func(row snapshot.Row) error {
		id, err := catalogSchoolID(row["module_id"])
		if err != nil {
			return err
		}
		document, err := catalogDocument(row["payload_json"])
		if err != nil {
			return err
		}
		payload, _ := document.(profileObject)
		self, _ := payload.get("self").(profileObject)
		if catalogValueString(self.get("id")) != id {
			return fmt.Errorf("public module %s identity mismatch", id)
		}
		record, err := catalogRecord("program", "module/"+id, payload, nil)
		if err != nil {
			return err
		}
		result = append(result, record)
		return nil
	})
	return result, err
}
func loadRelatedCatalog(ctx context.Context, source *snapshot.Database, metadata map[string]string, previous *programReceipt) (RelatedCatalog, error) {
	var result RelatedCatalog
	available, err := catalogAvailable(ctx, source, metadata, []string{substitutionTable})
	if err != nil {
		return result, err
	}
	if available {
		result.Rules, err = loadSubstitutions(ctx, source)
		if err != nil {
			return result, err
		}
	}
	available, err = catalogAvailable(ctx, source, metadata, []string{directoryPrefix + "entries", directoryPrefix + "endpoints", directoryPrefix + "members", catalogPaths})
	if err != nil {
		return result, err
	}
	if available {
		result.Directory, err = loadCatalogDirectory(ctx, source)
		if err != nil {
			return result, err
		}
	}
	hasTree, err := source.HasTable(ctx, programTree)
	if err != nil {
		return result, err
	}
	if hasTree {
		available, err = catalogAvailable(ctx, source, metadata, []string{programPlans, programModules, programMemberships})
		if err != nil {
			return result, err
		}
		if available && previous != nil {
			result.previousPrograms = previous
		} else if available {
			result.Programs, err = loadCatalogPrograms(ctx, source)
		}
	}
	return result, err
}
