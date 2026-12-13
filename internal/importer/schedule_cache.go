package importer

import "slices"

// Reuse only identity-independent summaries of untouched semester groups.
// The complete schedules and historical rows belong to a single import.
type scheduleSummary struct {
	source          map[int64]string
	counts          map[int64]int
	catalogTeachers string
}

func (p *academicPlan) prepareSchedules(source map[int64]string) {
	if len(source) == 0 {
		return
	}
	pairs := newGroupHash()
	addRows(pairs, p.TeacherPairs, sectionTeacherLine)
	p.slots = &scheduleSummary{source: source, counts: make(map[int64]int), catalogTeachers: pairs.sum()}
}

// Only consider this path after verifying every non-slot source and the
// completeness scope. Teacher identity changes can also affect catalog links.
func (p *academicPlan) changedScheduleTerms(terms map[int64]*termDigest, last *academicReference) []int64 {
	current := p.slots
	if current == nil || last == nil || last.plan.slots == nil {
		return nil
	}
	previous := last.plan.slots
	if current.catalogTeachers != previous.catalogTeachers || len(current.source) != len(terms) || len(previous.source) != len(terms) {
		return nil
	}
	var changed []int64
	for term := range terms {
		before, exists := previous.counts[term]
		if !exists || before <= 0 || current.source[term] == "" || previous.source[term] == "" || last.plan.Digests[semesterGroup(term)] == "" {
			return nil
		}
		if current.source[term] != previous.source[term] {
			changed = append(changed, term)
		}
	}
	// For a large change one complete ordered scan is simpler.
	if len(changed) == 0 || len(changed) > 4 || len(changed) == len(terms) {
		return nil
	}
	p.skippedSemesters = make(map[string]bool)
	for term := range terms {
		if slices.Contains(changed, term) {
			continue
		}
		key := semesterGroup(term)
		p.skippedSemesters[key] = true
		p.Digests[key] = last.plan.Digests[key]
		current.counts[term] = previous.counts[term]
		p.ScheduleCount += previous.counts[term]
	}
	slices.Sort(changed)
	return changed
}

func (p *academicPlan) needsHistory(changed map[string]bool) bool {
	for key := range p.skippedSemesters {
		if changed[key] {
			return true
		}
	}
	return false
}
