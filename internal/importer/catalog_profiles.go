package importer

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

type OfficialProfile struct {
	CourseBuild
	SemesterJwID, CourseJwID int64
	document                 string
	compressed               []byte
	documentSize             int
}
type CatalogProfiles struct {
	Courses, Sections                                 []OfficialProfile
	CourseIdentityConflicts, SectionIdentityConflicts int
}

// Decompression is needed once per fallback merge, digest and database
// write. Reuse the deflate window while keeping callers independent.
type profileReader struct {
	source bytes.Reader
	reader io.ReadCloser
	buffer [32 * 1024]byte
}

var profileReaders = sync.Pool{New: func() any { return &profileReader{} }}

func (p OfficialProfile) PayloadJSON() (string, error) {
	if p.compressed == nil {
		return p.document, nil
	}
	r := profileReaders.Get().(*profileReader)
	r.source.Reset(p.compressed)
	var err error
	if r.reader == nil {
		r.reader, err = zlib.NewReader(&r.source)
	} else {
		err = r.reader.(zlib.Resetter).Reset(&r.source, nil)
	}
	if err != nil {
		return "", err
	}

	// Restore into one allocation of the original size. Reading through EOF
	// also verifies the zlib checksum before a write or digest can use it.
	var doc strings.Builder
	doc.Grow(p.documentSize)
	_, err = io.CopyBuffer(&doc, r.reader, r.buffer[:])
	closeErr := r.reader.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if doc.Len() != p.documentSize {
		return "", io.ErrUnexpectedEOF
	}
	r.source.Reset(nil)
	profileReaders.Put(r)
	return doc.String(), nil
}

// A writer owns its compression window. Reset it between independent
// documents instead of allocating a new window for each profile.
func (p *OfficialProfile) compact(w *zlib.Writer) error {
	if len(p.document) < 2048 {
		return nil
	}
	var out bytes.Buffer
	w.Reset(&out)
	if _, err := io.WriteString(w, p.document); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	p.compressed, p.documentSize, p.document = out.Bytes(), len(p.document), ""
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
func mapOfficialProfile(row snapshot.Row, section bool, supplement profileObject) *OfficialProfile {
	id, ok := profileID(row["id"])
	code, codeIsString := row["code"].(string)
	document, documentIsString := row["payload_json"].(string)
	if !ok || !codeIsString || text(code) == "" || text(code) != code || !documentIsString {
		return nil
	}
	var payload map[string]any
	if supplement != nil {
		// A section needs only these three identity fields. The ordered
		// document is also used when supplementing the primary source.
		payload = map[string]any{"id": supplement.get("id"), "code": supplement.get("code"), "courseId": supplement.get("courseId")}
	} else if json.Unmarshal([]byte(document), &payload) != nil {
		return nil
	}
	payloadID, hasID := profileID(payload["id"])
	if !hasID || payloadID != id || payload["code"] != code {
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
		payloadCourse, hasCourse := profileID(payload["courseId"])
		if !ok || !hasSemester || !hasCourse || payloadCourse != course {
			return nil
		}
		profile.CourseJwID, profile.SemesterJwID = course, semester
	} else {
		name, _ := payload["name"].(map[string]any)
		profile.NameCN, profile.NameEN = text(name["cn"]), optionalText(name["en"])
		if profile.NameCN == "" && profile.NameEN != nil {
			profile.NameCN = *profile.NameEN
		}
		if profile.NameCN == "" {
			profile.NameCN = code
		}
		profile.Category = optionalText(payload["courseCategory"])
		profile.Classify = optionalText(payload["courseClassify"])
		profile.Type = optionalText(payload["courseType"])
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

// Merge only after validating the same identity in both tables. An
// incompatible fallback is ignored and counted without replacing the primary.
func mergeOfficialProfile(known OfficialProfile, next *OfficialProfile, section bool, payload profileObject) (bool, error) {
	previous, err := known.PayloadJSON()
	if err != nil {
		return false, err
	}
	preferred, err := parseProfileJSON(previous)
	if err != nil {
		return false, err
	}
	if payload == nil {
		payload, err = parseProfileJSON(next.document)
		if err != nil {
			return false, err
		}
	}
	if !sameProfileCourse(preferred, payload) {
		return false, nil
	}
	document, err := encodeProfileJSON(supplementProfile(preferred, payload))
	if err != nil {
		return false, err
	}
	if section {
		// No other typed section fields depend on the supplemented document.
		next.document = document
	} else {
		merged := mapOfficialProfile(snapshot.Row{"id": next.JwID, "code": next.Code, "payload_json": document}, false, nil)
		if merged == nil {
			return false, nil
		}
		*next = *merged
	}
	return true, nil
}

func readOfficialProfiles(ctx context.Context, source *snapshot.Database, tables []string, section bool) ([]OfficialProfile, int, error) {
	writer, err := zlib.NewWriterLevel(io.Discard, zlib.BestSpeed)
	if err != nil {
		return nil, 0, err
	}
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
		// Stage compact candidates without modifying previous sources. A later
		// duplicate can invalidate an earlier candidate in the same table.
		count, err := source.RowCount(ctx, table)
		if err != nil {
			return nil, conflicts, err
		}
		pending := make([]OfficialProfile, 0, count)
		rejected := map[int64]bool{}
		seen, invalid := map[int64]bool{}, map[int64]bool{}
		byKey := map[string]int64{}
		err = source.Each(ctx, table, func(row snapshot.Row) error {
			id, validID := profileID(row["id"])
			known, exists := combined[id]
			var supplement profileObject
			if section && exists {
				document, _ := row["payload_json"].(string)
				parsed, err := parseProfileJSON(document)
				if err != nil {
					invalid[id] = true
					return nil
				}
				supplement = parsed
			}
			profile := mapOfficialProfile(row, section, supplement)
			if profile == nil {
				if validID {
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
			if invalid[profile.JwID] {
				return nil
			}
			owner, owned := owners[key]
			if blockedIDs[profile.JwID] || blockedKeys[key] || (owned && owner != profile.JwID) || (exists && (profileIdentity(known, section) != key || known.Code != profile.Code)) {
				rejected[profile.JwID] = true
				return nil
			}
			if exists {
				ok, err := mergeOfficialProfile(known, profile, section, supplement)
				if err != nil {
					return err
				}
				if !ok {
					rejected[profile.JwID] = true
					return nil
				}
			}
			if err := profile.compact(writer); err != nil {
				return err
			}
			pending = append(pending, *profile)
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
		for id := range rejected {
			if !invalid[id] {
				conflicts++
			}
		}
		for _, profile := range pending {
			if invalid[profile.JwID] {
				continue
			}
			if _, exists := combined[profile.JwID]; !exists {
				order = append(order, profile.JwID)
			}
			combined[profile.JwID] = profile
			owners[profileIdentity(profile, section)] = profile.JwID
		}
	}
	result := make([]OfficialProfile, 0, len(order))
	for _, id := range order {
		result = append(result, combined[id])
	}
	return result, conflicts, nil
}

var courseProfileTables = []string{"catalog_teach_course_infos", "jw_catalog_course_infos"}
var sectionProfileTables = []string{"catalog_teach_lesson_infos", "jw_catalog_lesson_infos"}

func LoadCatalogProfiles(ctx context.Context, source *snapshot.Database) (CatalogProfiles, error) {
	var result CatalogProfiles
	var err error
	result.Courses, result.CourseIdentityConflicts, err = readOfficialProfiles(ctx, source, courseProfileTables, false)
	if err != nil {
		return result, err
	}
	result.Sections, result.SectionIdentityConflicts, err = readOfficialProfiles(ctx, source, sectionProfileTables, true)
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
