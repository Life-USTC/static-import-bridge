package importer

import (
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestYoungReuseRequiresAllSourceEvidence(t *testing.T) {
	source := youngReceiptDB(t, historyFixture)
	meta := historyMetadata()
	// These keys isolate the importer checks on builds without SQLite DBSTAT.
	// The snapshot package verifies the actual page and overflow digests.
	inputs := snapshot.Fingerprints{}
	for _, name := range []string{activeList, endedList, "upstream_fetches", youngPayloadTable, youngSeriesTable, youngTitlesTable, youngNamesTable} {
		inputs[name] = "verified"
	}
	ctx := t.Context()
	full, err := loadYoungPlan(ctx, source, meta)
	if err != nil || full.count() != 7 || full.SyncedAt == nil {
		t.Fatal("full source", err)
	}
	generation := Generation{full.SyncedAt.Add(time.Hour), strings.Repeat("3", 64), TransformRevision}
	cache := &AcademicCache{}
	cache.rememberYoung(generation, meta, full, inputs)
	if cache.young.Load() == nil {
		t.Fatal("missing committed result")
	}
	miss := func(meta map[string]string, keys snapshot.Fingerprints) {
		t.Helper()
		plan, err := cache.planYoung(ctx, source, meta, keys)
		if err != nil || plan.reused != nil || len(plan.Events) != 7 {
			t.Fatal("expected full source load", err)
		}
	}
	miss(meta, nil)
	for key := range inputs {
		changed := maps.Clone(inputs)
		changed[key] = "different"
		miss(meta, changed)
		delete(changed, key)
		miss(meta, changed)
		partial := &AcademicCache{}
		partial.rememberYoung(generation, meta, full, changed)
		if partial.young.Load() != nil {
			t.Fatalf("cached a source missing %s", key)
		}
	}
	for _, clock := range []string{"2026-11-30T23:59:00Z", "2026-12-01T00:00:01Z", "2026-12-01T00:00:00.000Z", ""} {
		m := maps.Clone(meta)
		m["young_events_synced_at"] = clock
		miss(m, inputs)
	}
	partial := maps.Clone(meta)
	partial["young_events_mode"] = "partial"
	miss(partial, inputs)
	hit, err := cache.planYoung(ctx, source, meta, inputs)
	if err != nil || hit.reused == nil || hit.count() != full.count() || hit.Events != nil || hit.Observations != nil || hit.Names != nil {
		t.Fatal("expected count only", err)
	}
	current := State{GeneratedAt: generation.GeneratedAt, SHA256: generation.SHA256, Revision: generation.Revision, YoungSyncedAt: full.SyncedAt}
	if err = hit.recheck(ctx, source, meta, &current); err != nil || hit.reused == nil {
		t.Fatal("matching locked generation", err)
	}
	for name, change := range map[string]func(*State){
		"different digest":          func(s *State) { s.SHA256 = strings.Repeat("4", 64) },
		"concurrent import":         func(s *State) { s.GeneratedAt = s.GeneratedAt.Add(time.Minute); s.SHA256 = strings.Repeat("5", 64) },
		"different generation time": func(s *State) { s.GeneratedAt = s.GeneratedAt.Add(-time.Minute) },
		"old revision":              func(s *State) { s.Revision-- },
		"missing clock":             func(s *State) { s.YoungSyncedAt = nil },
		"clock rollback":            func(s *State) { older := s.YoungSyncedAt.Add(-time.Minute); s.YoungSyncedAt = &older },
		"advanced clock":            func(s *State) { newer := s.YoungSyncedAt.Add(time.Minute); s.YoungSyncedAt = &newer },
	} {
		t.Run(name, func(t *testing.T) {
			state, plan := current, hit
			change(&state)
			if err := plan.recheck(ctx, source, meta, &state); err != nil || !reflect.DeepEqual(plan, full) {
				t.Fatal("did not reload the original events and receipts", err)
			}
		})
	}
	if err = hit.recheck(ctx, source, meta, nil); err != nil || !reflect.DeepEqual(hit, full) {
		t.Fatal("missing global state", err)
	}
}
