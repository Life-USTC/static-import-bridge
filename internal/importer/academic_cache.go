package importer

import (
	"maps"
	"reflect"
	"sync/atomic"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

// Each worker can retain the previous committed reference rows. The cache
// does not own a database connection and never retains section, schedule,
// observation or official document payloads.
type AcademicCache struct {
	previous atomic.Pointer[academicReference]
	young    atomic.Pointer[validatedYoung]
}

type academicReference struct {
	inputs   snapshot.Fingerprints
	scope    Completeness
	plan     academicPlan
	counts   RecordCounts
	programs *programReceipt
}

// A program receipt is small and immutable. Reuse also requires current
// metadata counts and the same database digest under the import lock.
type programReceipt struct {
	digest                    string
	studyPlans, publicModules int
}

func (last *academicReference) programsFor(inputs snapshot.Fingerprints) *programReceipt {
	if last == nil || last.programs == nil {
		return nil
	}
	for _, table := range []string{programTree, programPlans, programModules, programMemberships} {
		if inputs[table] == "" || inputs[table] != last.inputs[table] {
			return nil
		}
	}
	return last.programs
}

func (c *AcademicCache) load(inputs snapshot.Fingerprints, scope Completeness) (*academicPlan, RecordCounts) {
	if c == nil || len(inputs) == 0 {
		return nil, nil
	}
	last := c.previous.Load()
	if last == nil || !last.inputs.Equal(inputs) || !reflect.DeepEqual(scope, last.scope) {
		return nil, nil
	}
	plan := last.plan
	return &plan, maps.Clone(last.counts)
}

func referenceFor(inputs snapshot.Fingerprints, scope Completeness, p *academicPlan, counts RecordCounts) *academicReference {
	if len(inputs) == 0 {
		return nil
	}
	keys := make([]OfficialProfile, len(p.Profiles.Courses))
	for i, row := range p.Profiles.Courses {
		keys[i].JwID, keys[i].Code = row.JwID, row.Code
	}
	// Retain a whitelist, never a copy of a complete history with a few fields
	// cleared. A newly introduced large input must not become resident by default.
	summary := academicPlan{
		slots:          p.slots,
		Infrastructure: p.Infrastructure, TeachingLookups: p.TeachingLookups,
		Semesters: p.Semesters, Departments: p.Departments, Placeholders: p.Placeholders,
		Courses: p.Courses, OfficialOnly: p.OfficialOnly, Lookups: p.Lookups, Teachers: p.Teachers,
		Profiles: CatalogProfiles{Courses: keys}, Digests: p.Digests, profileContext: p.profileContext, parentCourses: p.parentCourses,
	}
	return &academicReference{inputs: inputs, scope: scope, plan: summary, counts: maps.Clone(counts)}
}

// A slot-only change cannot affect campuses, courses or lookups. It can
// affect teacher identities. The plan always resolves those from new rows.
func (last *academicReference) onlySchedules(inputs snapshot.Fingerprints, scope Completeness) bool {
	if last == nil || len(inputs) == 0 || !reflect.DeepEqual(scope, last.scope) {
		return false
	}
	rest := func(f snapshot.Fingerprints) snapshot.Fingerprints {
		other := maps.Clone(f)
		delete(other, snapshot.ScheduleTable)
		return other
	}
	return rest(inputs).Equal(rest(last.inputs))
}
