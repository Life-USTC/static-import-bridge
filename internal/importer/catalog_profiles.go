package importer

import (
	"bytes"
	"compress/zlib"
	"context"
	"io"
	"strconv"
	"unicode/utf16"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

type OfficialProfile struct {
	CourseBuild
	SemesterJwID, CourseJwID int64
	document                 string
	compressed               []byte
}
type CatalogProfiles struct {
	Courses, Sections                                 []OfficialProfile
	CourseIdentityConflicts, SectionIdentityConflicts int
}

func (p OfficialProfile) PayloadJSON() (string, error) {
	if p.compressed == nil {
		return p.document, nil
	}
	r, err := zlib.NewReader(bytes.NewReader(p.compressed))
	if err != nil {
		return "", err
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	return string(data), err
}
func (p *OfficialProfile) compact() error {
	if len(utf16.Encode([]rune(p.document))) < 4096 {
		return nil
	}
	var out bytes.Buffer
	w, err := zlib.NewWriterLevel(&out, zlib.BestSpeed)
	if err != nil {
		return err
	}
	if _, err = io.WriteString(w, p.document); err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		return err
	}
	p.compressed, p.document = out.Bytes(), ""
	return nil
}
func profileID(value any) (int64, bool) {
	switch n := value.(type) {
	case int64:
		return n, n > 0 && n <= 2147483647
	case float64:
		if n > 0 && n <= 2147483647 && n == float64(int64(n)) {
			return int64(n), true
		}
	}
	return 0, false
}
func mapOfficialProfile(row snapshot.Row, section bool) *OfficialProfile {
	id, ok := profileID(row["id"])
	code, codeIsString := row["code"].(string)
	document, documentIsString := row["payload_json"].(string)
	if !ok || !codeIsString || text(code) == "" || text(code) != code || !documentIsString {
		return nil
	}
	payload, err := parseProfileJSON(document)
	if err != nil {
		return nil
	}
	payloadID, hasID := profileID(payload.get("id"))
	if !hasID || payloadID != id || payload.get("code") != code {
		return nil
	}
	profile := &OfficialProfile{CourseBuild: CourseBuild{JwID: id, Code: code}, document: document}
	if section {
		course, ok := profileID(row["courseId"])
		context := row["semester_id"]
		if value, ok := context.(string); ok && nonnegativeInteger.MatchString(value) {
			context, _ = strconv.ParseInt(value, 10, 64)
		}
		semester, hasSemester := profileID(context)
		payloadCourse, hasCourse := profileID(payload.get("courseId"))
		if !ok || !hasSemester || !hasCourse || payloadCourse != course {
			return nil
		}
		profile.CourseJwID, profile.SemesterJwID = course, semester
	} else {
		name, _ := payload.get("name").(profileObject)
		profile.NameCN, profile.NameEN = text(name.get("cn")), optionalText(name.get("en"))
		if profile.NameCN == "" && profile.NameEN != nil {
			profile.NameCN = *profile.NameEN
		}
		if profile.NameCN == "" {
			profile.NameCN = code
		}
		profile.Category = optionalText(payload.get("courseCategory"))
		profile.Classify = optionalText(payload.get("courseClassify"))
		profile.Type = optionalText(payload.get("courseType"))
	}
	return profile
}
func profileIdentity(p OfficialProfile, section bool) string {
	if section {
		return strconv.FormatInt(p.SemesterJwID, 10) + ":" + strconv.FormatInt(p.JwID, 10)
	}
	return p.Code
}
func profilePrimitiveEqual(a, b any) bool {
	switch a.(type) {
	case nil, string, float64, bool:
		return a == b
	}
	return false
}
func sameProfileCourse(a, b profileObject) bool {
	left, leftExists := a.lookup("courseId")
	right, rightExists := b.lookup("courseId")
	return leftExists == rightExists && profilePrimitiveEqual(left, right)
}
func readOfficialProfiles(ctx context.Context, source *snapshot.Database, tables []string, section bool) ([]OfficialProfile, int, error) {
	combined := map[int64]OfficialProfile{}
	order := []int64{}
	owners, blockedKeys := map[string]int64{}, map[string]bool{}
	blockedIDs := map[int64]bool{}
	conflicts := 0
	for _, table := range tables {
		exists, err := source.HasTable(ctx, table)
		if err != nil {
			return nil, conflicts, err
		}
		if !exists {
			continue
		}
		seen, invalid := map[int64]bool{}, map[int64]bool{}
		byKey := map[string]int64{}
		err = source.Each(ctx, table, func(row snapshot.Row) error {
			profile := mapOfficialProfile(row, section)
			if profile == nil {
				if id, ok := profileID(row["id"]); ok {
					invalid[id] = true
				} else {
					conflicts++
				}
				return nil
			}
			key := profileIdentity(*profile, section)
			if seen[profile.JwID] {
				invalid[profile.JwID] = true
			}
			if owner, exists := byKey[key]; exists && owner != profile.JwID {
				invalid[owner], invalid[profile.JwID] = true, true
			}
			seen[profile.JwID], byKey[key] = true, profile.JwID
			return nil
		})
		if err != nil {
			return nil, conflicts, err
		}
		conflicts += len(invalid)
		for id := range invalid {
			if _, exists := combined[id]; !exists {
				blockedIDs[id] = true
			}
		}
		for key, id := range byKey {
			if _, exists := owners[key]; invalid[id] && !exists {
				blockedKeys[key] = true
			}
		}
		err = source.Each(ctx, table, func(row snapshot.Row) error {
			profile := mapOfficialProfile(row, section)
			if profile == nil || invalid[profile.JwID] {
				return nil
			}
			key := profileIdentity(*profile, section)
			known, exists := combined[profile.JwID]
			owner, owned := owners[key]
			payload, _ := parseProfileJSON(profile.document)
			var preferred profileObject
			if exists {
				document, err := known.PayloadJSON()
				if err != nil {
					return err
				}
				preferred, err = parseProfileJSON(document)
				if err != nil {
					return err
				}
			}
			if blockedIDs[profile.JwID] || blockedKeys[key] || (owned && owner != profile.JwID) || (exists && (profileIdentity(known, section) != key || known.Code != profile.Code || !sameProfileCourse(preferred, payload))) {
				conflicts++
				return nil
			}
			if exists {
				document, err := encodeProfileJSON(supplementProfile(preferred, payload))
				if err != nil {
					return err
				}
				merged := mapOfficialProfile(snapshot.Row{"id": profile.JwID, "code": profile.Code, "courseId": profile.CourseJwID, "semester_id": profile.SemesterJwID, "payload_json": document}, section)
				if merged != nil {
					profile = merged
				} else {
					profile = &known
				}
			} else {
				order = append(order, profile.JwID)
			}
			if err := profile.compact(); err != nil {
				return err
			}
			combined[profile.JwID], owners[key] = *profile, profile.JwID
			return nil
		})
		if err != nil {
			return nil, conflicts, err
		}
	}
	result := make([]OfficialProfile, 0, len(order))
	for _, id := range order {
		result = append(result, combined[id])
	}
	return result, conflicts, nil
}
func LoadCatalogProfiles(ctx context.Context, source *snapshot.Database) (CatalogProfiles, error) {
	var result CatalogProfiles
	var err error
	result.Courses, result.CourseIdentityConflicts, err = readOfficialProfiles(ctx, source, []string{"catalog_teach_course_infos", "jw_catalog_course_infos"}, false)
	if err != nil {
		return result, err
	}
	result.Sections, result.SectionIdentityConflicts, err = readOfficialProfiles(ctx, source, []string{"catalog_teach_lesson_infos", "jw_catalog_lesson_infos"}, true)
	return result, err
}
func OfficialCourseBuilds(courses []CourseBuild, profiles CatalogProfiles) []CourseBuild {
	ids, codes := map[int64]bool{}, map[string]bool{}
	for _, c := range courses {
		ids[c.JwID], codes[c.Code] = true, true
	}
	result := []CourseBuild{}
	for _, p := range profiles.Courses {
		if !ids[p.JwID] && !codes[p.Code] {
			result = append(result, p.CourseBuild)
		}
	}
	return result
}
