package importer

import (
	"regexp"
	"strings"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

var attachmentSuffix = regexp.MustCompile(`^[a-z0-9]+$`)

// School-local times have no zone. Reject alternate date formats and
// explicit offsets instead of interpreting them in the importing host's zone.
func activityTime(v any) *time.Time {
	s := strings.Replace(youngText(v), " ", "T", 1)
	const short = "2006-01-02T15:04"
	layout := short
	switch len(s) {
	case len(short):
	case len(short) + 3:
		layout += ":05"
	default:
		return nil
	}
	parsed, err := time.Parse(layout+"Z07:00", s+"+08:00")
	if err != nil {
		return nil
	}
	return new(parsed.UTC())
}

func activityFlag(v any) *bool {
	if flag, ok := v.(bool); ok {
		return &flag
	}
	switch youngText(v) {
	case "0":
		return new(false)
	case "1":
		return new(true)
	default:
		return nil
	}
}

func activityList(v any, attachments bool) TextArray {
	var out TextArray
	seen := make(map[string]bool)
	for token := range strings.SplitSeq(youngText(v), ",") {
		token = strings.TrimSpace(token)
		if attachments {
			token = strings.ToLower(strings.TrimPrefix(token, "."))
			if !attachmentSuffix.MatchString(token) {
				continue
			}
		}
		if token != "" && !seen[token] {
			out = append(out, token)
			seen[token] = true
		}
	}
	return out
}

// Only plain CSV is trimmed and split. Array values are opaque, so "a,b"
// can identify a single organization. Invalid tokens suppress deletions.
func organizationMembership(value any) *membership {
	evidence := &membership{Complete: true}
	seen := make(map[string]bool)
	add := func(v any) {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			evidence.Complete = false
			return
		}
		if !seen[s] {
			evidence.IDs = append(evidence.IDs, s)
			seen[s] = true
		}
	}
	switch data := value.(type) {
	case string:
		if data != "" {
			for token := range strings.SplitSeq(data, ",") {
				add(strings.TrimSpace(token))
			}
		}
	case []any:
		for _, v := range data {
			add(v)
		}
	case []string:
		for _, v := range data {
			add(v)
		}
	default:
		return nil
	}
	return evidence
}

func addVenue(slots []venue, row snapshot.Row) []venue {
	name, start := youngOptionalText(row["placeInfo"]), youngOptionalText(row["placeSt"])
	if name == nil && start == nil {
		return slots
	}
	return append(slots, venue{Name: name, Starts: start, Ends: youngOptionalText(row["placeEt"])})
}

// The event display columns come from the school projection. Canonical
// modules never replace the source code or the raw observation payload.
func mapActivity(row snapshot.Row, active bool, raw string, places []venue, arrays map[string][]string) activity {
	str := func(key string) *string { return youngOptionalText(row[key]) }
	roles := map[string]*membership{"organizing_unit": youngUnit(row["businessDeptId"])}
	for _, role := range []string{"organizer", "sponsor"} {
		value := row[role]
		if array, ok := arrays[role]; ok {
			value = array
		}
		roles[role] = organizationMembership(value)
	}
	e := activityRow{
		YoungID: youngText(row["id"]), Name: youngText(row["itemName"]), RawJSON: raw,
		IsActive: active, Places: places,
		Category: str("itemCategory_dictText"), CategoryCode: str("itemCategory"),
		Module: str("module_dictText"), ModuleCode: str("module"),
		Form: str("form_dictText"), FormCode: str("form"),
		ActivityLevel: str("activityLevel_dictText"), ActivityLevelCode: str("activityLevel"),
		DepartmentID: str("businessDeptId"), Organizer: str("organizer_dictText"), Sponsor: str("sponsor_dictText"),
		UpstreamOrganizerIDs: activityList(row["organizer"], false), UpstreamSponsorIDs: activityList(row["sponsor"], false),
		TagIDs: activityList(row["itemLable"], false), ExternalSponsor: str("ewSponsor"),
		Status: str("itemStatus_dictText"), ActivityStatusCode: str("itemStatus"), SignupStatusCode: str("applyStatus"),
		RequiresSignup: activityFlag(row["needApply"]), RequiresSignupInfo: activityFlag(row["needSignInfo"]),
		SignupScopeCode: str("applyRange"), SignupDepartmentIDs: activityList(row["rangeDeptIds"], false),
		AllowedAttachmentTypes: activityList(row["attaType"], true),
		IsOnline:               activityFlag(row["onlineStatus"]), OnlineMeetingInfo: str("onlineMeetingApp"),
		Location: str("placeInfo"), ImageURL: str("pic"), Grades: str("nj"), Description: str("baseContent"),
		ParticipationNotes: str("conceive"), ContactName: str("linkMan"), ContactTel: str("tel"),
		Hours: floatPointer(row["validHour"]), Duration: floatPointer(row["duration"]),
		ServiceHour: floatPointer(row["serviceHour"]), SumHours: floatPointer(row["sumHours"]),
		Capacity: intPointer(row["peopleNum"]), AppliedCount: intPointer(row["applyNum"]),
		SumPersons: intPointer(row["sumPersons"]), PartakeNum: intPointer(row["partakeNum"]),
		FavCount: intPointer(row["favCount"]), LimitNum: intPointer(row["itemLimitNum"]),
		StartAt: activityTime(row["st"]), EndAt: activityTime(row["et"]),
		ApplyStartAt: activityTime(row["applySt"]), ApplyEndAt: activityTime(row["applyEt"]),
		CreatedAtUpstream: activityTime(row["createTime"]), UpdatedAtUpstream: activityTime(row["updateTime"]),
		AuditedAt: activityTime(row["auditTime"]),
	}
	if e.Name == "" {
		e.Name = e.YoungID
	}
	if e.ModuleCode != nil {
		if canonical, ok := youngModuleLabels[*e.ModuleCode]; ok {
			e.Module = &canonical
		}
	}
	if e.Organizer == nil {
		e.Organizer = e.Sponsor
	}
	if e.Hours == nil {
		e.Hours = floatPointer(row["hours"])
	}
	if s := e.ExternalSponsor; s != nil && (*s == "无" || *s == "暂无") {
		e.ExternalSponsor = nil
	}
	unit := row["businessDeptName"]
	if unit == nil {
		unit = row["bussinessDeptName"]
	}
	if name, ok := unit.(string); ok {
		e.Department = &name
	}
	return activity{activityRow: e, roles: roles}
}
