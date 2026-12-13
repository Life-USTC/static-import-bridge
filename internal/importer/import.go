package importer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

type ImportConfig struct {
	Reuse               *AcademicCache
	Path                string
	SHA256              string
	ManifestGeneratedAt string
	DryRun              bool
}

type ImportSnapshot struct {
	SHA256        string `json:"sha256"`
	SchemaVersion string `json:"schemaVersion"`
	GeneratedAt   string `json:"generatedAt"`
}

type Reconciliation struct {
	SectionPresence       any                  `json:"sectionPresence"`
	OfficialProfiles      *ProfileStats        `json:"officialProfiles,omitempty"`
	OfficialRelationships *RelatedCatalogStats `json:"officialRelationships,omitempty"`
}

type RecordCounts map[string]int64
type Report struct {
	Mode                 string                `json:"mode"`
	Outcome              string                `json:"outcome"`
	Snapshot             ImportSnapshot        `json:"snapshot"`
	SourceAvailability   snapshot.Availability `json:"sourceAvailability"`
	PlannedRecordCounts  RecordCounts          `json:"plannedRecordCounts"`
	DatabaseRecordCounts RecordCounts          `json:"databaseRecordCounts"`
	Reconciliation       Reconciliation        `json:"reconciliation"`
}

func (p *academicPlan) counts(young youngPlan) RecordCounts {
	return RecordCounts{
		"semesters": int64(len(p.Semesters)), "departments": int64(len(p.Departments) + len(p.Placeholders)),
		"courses": int64(len(p.Courses) + len(p.OfficialOnly)), "sections": int64(len(p.Sections)),
		"teachers": int64(len(p.Teachers)), "scheduleGroups": int64(len(p.Groups)), "schedules": int64(p.ScheduleCount),
		"exams": int64(len(p.Exams)), "rooms": int64(len(p.Rooms)), "buildings": int64(len(p.Buildings)),
		"campuses": int64(len(p.Campuses)), "adminClasses": int64(len(p.AdminClasses)), "youngEvents": int64(len(young.Events)),
	}
}

func databaseCounts(tx *gorm.DB) (RecordCounts, error) {
	counts := RecordCounts{}
	for _, item := range []struct {
		key   string
		model any
	}{
		{"semesters", &Semester{}}, {"departments", &Department{}}, {"courses", &Course{}}, {"sections", &Section{}},
		{"teachers", &Teacher{}}, {"scheduleGroups", &ScheduleGroup{}}, {"schedules", &Schedule{}}, {"exams", &Exam{}},
		{"rooms", &Room{}}, {"buildings", &Building{}}, {"campuses", &Campus{}}, {"adminClasses", &AdminClass{}}, {"youngEvents", &activityRow{}},
	} {
		var count int64
		if err := tx.Model(item.model).Count(&count).Error; err != nil {
			return nil, err
		}
		counts[item.key] = count
	}
	return counts, nil
}

type importPlan struct {
	reused bool
	*academicPlan
	scope      Completeness
	generation Generation
	young      youngPlan
	related    RelatedCatalog
	programs   *programReceipt
}

func (p *importPlan) changes(tx *gorm.DB) (map[string]bool, bool, error) {
	keys := slices.Collect(maps.Keys(p.Digests))
	var previous []State
	if err := tx.Where("id IN ?", append(keys, "global", sectionCoreSource)).Find(&previous).Error; err != nil {
		return nil, false, err
	}
	changed := map[string]bool{}
	for _, key := range keys {
		changed[key] = true
	}
	var global, coreSource State
	for _, row := range previous {
		switch row.ID {
		case "global":
			global = row
		case sectionCoreSource:
			coreSource = row
		default:
			if row.Revision == p.generation.Revision && row.SHA256 == p.Digests[row.ID] {
				delete(changed, row.ID)
			}
		}
	}
	tracked := global.ID != "" && coreSource.ID != "" && global.SHA256 == coreSource.SHA256 && global.Revision == coreSource.Revision
	return changed, tracked, nil
}

func (p *importPlan) apply(ctx context.Context, tx *gorm.DB, source *snapshot.Database, report *Report) error {
	changed, tracked, err := p.changes(tx)
	if err != nil {
		return err
	}
	// A concurrent worker might have replaced PostgreSQL state in the
	// interval between fingerprinting and acquiring the transaction lock.
	if (p.reused && len(changed) > 0) || p.needsHistory(changed) {
		p.academicPlan, err = buildAcademicPlan(ctx, source, p.scope)
		if err != nil {
			return err
		}
		if changed, tracked, err = p.changes(tx); err != nil {
			return err
		}
		report.PlannedRecordCounts = p.counts(p.young)
	}
	// A different worker can commit between source mapping and our lock.
	// The summary has identity keys, so a missing official group requires
	// restoring its source documents before the first reference write.
	if p.reusedProfiles && changed[officialProfilesGroup] {
		p.Profiles, err = LoadCatalogProfiles(ctx, source)
		if err != nil {
			return err
		}
	}
	refs, blocked, err := p.writeReferences(tx)
	if err != nil {
		return fmt.Errorf("reference data: %w", err)
	}
	var semesters []int64
	for _, key := range p.scope.SectionSemesterJwIDs {
		id, ok := refs.Semesters[key]
		if !ok {
			return fmt.Errorf("missing scoped semester %d", key)
		}
		semesters = append(semesters, id)
	}
	sections, err := p.writeSections(tx, refs.SectionReferences, p.scope, changed)
	if err != nil {
		return fmt.Errorf("sections: %w", err)
	}
	if changed[officialProfilesGroup] && len(p.Profiles.Courses)+len(p.Profiles.Sections)+p.Profiles.CourseIdentityConflicts+p.Profiles.SectionIdentityConflicts > 0 {
		var combined int
		if sections.wroteProfiles {
			combined = len(p.Profiles.Sections)
			p.Profiles.Sections = nil
		}
		counts, err := UpsertOfficialProfiles(tx, p.Profiles, blocked)
		if err != nil {
			return fmt.Errorf("official profiles: %w", err)
		}
		counts.Sections += combined
		report.Reconciliation.OfficialProfiles = &counts
	}
	p.Profiles = CatalogProfiles{}
	if err = p.writeHistory(ctx, tx, source, refs, sections); err != nil {
		return fmt.Errorf("academic history: %w", err)
	}
	report.Reconciliation.OfficialRelationships, p.programs, err = p.related.replace(ctx, tx, source)
	if err != nil {
		return fmt.Errorf("related catalog: %w", err)
	}
	synced, err := syncYoung(tx, p.young)
	if err != nil {
		return fmt.Errorf("Young observations: %w", err)
	}
	counts, err := databaseCounts(tx)
	if err != nil {
		return err
	}
	presence, err := ReconcileSectionPresence(tx, PresenceInput{ObservedAt: p.generation.GeneratedAt, SemesterIDs: semesters, SeenSectionJwIDs: p.scope.SectionJwIDs, SnapshotSHA256: p.generation.SHA256})
	if err != nil {
		return fmt.Errorf("section presence: %w", err)
	}
	report.Reconciliation.SectionPresence = presence
	if !tracked || presence.DeactivatedCount > 0 || presence.ReactivatedCount > 0 {
		changed[sectionCoreGroup] = true
	}
	for _, id := range slices.Sorted(maps.Keys(changed)) {
		state := p.generation
		state.SHA256 = p.Digests[id]
		if err = Record(tx, id, state, nil); err != nil {
			return err
		}
	}
	if err = Record(tx, sectionCoreSource, p.generation, nil); err != nil {
		return err
	}
	if err = Record(tx, "global", p.generation, synced); err != nil {
		return err
	}
	if report.Mode == "dry-run" {
		return errDryRun
	}
	report.DatabaseRecordCounts = counts
	return nil
}

var errDryRun = errors.New("dry run complete")

// The database stores millisecond timestamps. The published manifest also
// covers the remaining digits of the SQLite generation before truncation.
func submillis(input string) string {
	_, fraction, found := strings.Cut(input, ".")
	if !found {
		return ""
	}
	if i := strings.IndexAny(fraction, "Z+-"); i >= 0 {
		fraction = fraction[:i]
	}
	if len(fraction) <= 3 {
		return ""
	}
	return strings.TrimRight(fraction[3:], "0")
}

// RunImport applies a previously verified immutable snapshot. Mapping has no
// side effects. Take the advisory lock once to avoid expensive replay planning,
// then re-check the generation in the transaction holding every write.
func RunImport(ctx context.Context, db *gorm.DB, config ImportConfig) (Report, error) {
	var report Report
	source, err := snapshot.OpenDatabase(config.Path)
	if err != nil {
		return report, err
	}
	defer source.Close()
	meta, err := source.Metadata(ctx)
	if err != nil {
		return report, err
	}
	if meta["schema_version"] != "6" {
		return report, errors.New("unsupported snapshot schema")
	}
	now := time.Now()
	stamp, err := ParseSnapshotTime(meta["generated_at"], now)
	if err != nil {
		return report, err
	}
	if config.ManifestGeneratedAt != "" {
		published, err := ParseSnapshotTime(config.ManifestGeneratedAt, now)
		if err != nil || !published.Equal(stamp) || submillis(config.ManifestGeneratedAt) != submillis(meta["generated_at"]) {
			return report, errors.New("SQLite generation differs from manifest")
		}
	}
	generation := Generation{stamp, config.SHA256, TransformRevision}
	if err = generation.validate(); err != nil {
		return report, err
	}
	scope, err := ValidateCompleteness(ctx, source, meta)
	if err != nil {
		return report, err
	}
	report = Report{
		Mode: "apply", Outcome: "unchanged",
		Snapshot:           ImportSnapshot{config.SHA256, meta["schema_version"], meta["generated_at"]},
		SourceAvailability: snapshot.Availability{Curriculum: append([]int64{}, scope.UnavailableCurriculumSemesterJwIDs...), Exams: append([]int64{}, scope.UnavailableExamSemesterJwIDs...)},
		Reconciliation:     Reconciliation{SectionPresence: map[string]string{"status": "already-applied"}},
	}
	if config.DryRun {
		report.Mode = "dry-run"
	} else {
		var done bool
		err = Transaction(ctx, db, func(tx *gorm.DB) error { var err error; done, err = Check(tx, generation); return err })
		if err != nil || done {
			return report, err
		}
	}
	plan := importPlan{scope: scope, generation: generation}
	var inputs snapshot.Fingerprints
	var last *academicReference
	if config.Reuse != nil && !config.DryRun {
		inputs = source.AcademicFingerprints(ctx)
		last = config.Reuse.previous.Load()
	}
	plan.academicPlan, report.PlannedRecordCounts = config.Reuse.load(inputs, scope)
	plan.reused = plan.academicPlan != nil
	if !plan.reused {
		if plan.academicPlan, err = planAcademicInputs(ctx, source, scope, inputs, last); err != nil {
			return Report{}, fmt.Errorf("academic plan: %w", err)
		}
	}
	if plan.related, err = loadRelatedCatalog(ctx, source, meta, last.programsFor(inputs)); err != nil {
		return report, err
	}
	if plan.young.Events, err = LoadYoungEvents(ctx, source, meta); err != nil {
		return report, err
	}
	if plan.young.SyncedAt, err = YoungSnapshotSyncedAt(ctx, source, meta); err != nil {
		return report, err
	}
	if plan.young.SyncedAt != nil {
		if plan.young.YoungReceipts, err = LoadYoungReceipts(ctx, source); err != nil {
			return report, err
		}
	}
	var candidate *academicReference
	if plan.reused {
		report.PlannedRecordCounts["youngEvents"] = int64(len(plan.young.Events))
	} else {
		report.PlannedRecordCounts = plan.counts(plan.young)
		candidate = referenceFor(inputs, scope, plan.academicPlan, report.PlannedRecordCounts)
	}
	err = Transaction(ctx, db, func(tx *gorm.DB) error {
		done, err := Check(tx, generation)
		if err != nil || done && !config.DryRun {
			return err
		}
		return plan.apply(ctx, tx, source, &report)
	})
	if config.DryRun && errors.Is(err, errDryRun) {
		report.Outcome = "rolled-back"
		return report, nil
	}
	if err != nil {
		return Report{}, err
	}
	if report.DatabaseRecordCounts != nil {
		report.Outcome = "committed"
		if candidate != nil {
			candidate.programs = plan.programs
			config.Reuse.previous.Store(candidate)
		}
	}
	return report, nil
}
