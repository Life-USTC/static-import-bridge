package importer

import (
	"context"
	"errors"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

// A full Young import can be validated once across publications. Keep the
// count for reporting and the evidence needed to prove a no-op. Mapped
// events, organization names and observation payloads are never retained.
type validatedYoung struct {
	generation Generation
	inputs     snapshot.Fingerprints
	clock      string
	count      int64
}

func (plan youngPlan) count() int64 {
	if plan.reused != nil {
		return plan.reused.count
	}
	return int64(len(plan.Events))
}

func (cache *AcademicCache) rememberYoung(generation Generation, meta map[string]string, plan youngPlan, inputs snapshot.Fingerprints) {
	if cache == nil {
		return
	}
	if meta["young_events_mode"] != "full" || plan.SyncedAt == nil || (plan.Events == nil && plan.reused == nil) {
		cache.young.Store(nil)
		return
	}
	// Older snapshots can omit any of the history or provenance tables.
	// They still go through the normal loader for every generation.
	for _, table := range []string{activeList, endedList, "upstream_fetches", youngPayloadTable, youngSeriesTable, youngTitlesTable, youngNamesTable} {
		if inputs[table] == "" {
			cache.young.Store(nil)
			return
		}
	}
	cache.young.Store(&validatedYoung{
		generation: generation, inputs: inputs,
		clock: meta["young_events_synced_at"], count: plan.count(),
	})
}

func (cache *AcademicCache) planYoung(ctx context.Context, source *snapshot.Database, meta map[string]string, inputs snapshot.Fingerprints) (youngPlan, error) {
	if cache != nil && meta["young_events_mode"] == "full" {
		prior := cache.young.Load()
		if prior != nil && meta["young_events_synced_at"] == prior.clock && inputs.Equal(prior.inputs) {
			stamp, err := YoungSnapshotSyncedAt(ctx, source, meta)
			if err != nil {
				return youngPlan{}, err
			}
			if stamp != nil {
				return youngPlan{SyncedAt: stamp, reused: prior}, nil
			}
		}
	}
	return loadYoungPlan(ctx, source, meta)
}

// A different importer can commit after the source comparison. Under the
// write lock, require the exact committed generation and source clock.
// Otherwise load the rows again so syncYoung can make its usual decision.
func (plan *youngPlan) recheck(ctx context.Context, source *snapshot.Database, meta map[string]string, state *State) error {
	prior := plan.reused
	if prior == nil {
		return nil
	}
	same, err := Allows(state, prior.generation)
	if err == nil && same && state.YoungSyncedAt != nil && plan.SyncedAt != nil && state.YoungSyncedAt.Equal(*plan.SyncedAt) {
		return nil
	}
	full, err := loadYoungPlan(ctx, source, meta)
	if err != nil {
		return err
	}
	if full.count() != prior.count {
		return errors.New("Young snapshot changed during import")
	}
	*plan = full
	return nil
}

func loadYoungPlan(ctx context.Context, source *snapshot.Database, meta map[string]string) (youngPlan, error) {
	var plan youngPlan
	var err error
	if plan.Events, err = LoadYoungEvents(ctx, source, meta); err != nil {
		return youngPlan{}, err
	}
	if plan.SyncedAt, err = YoungSnapshotSyncedAt(ctx, source, meta); err != nil {
		return youngPlan{}, err
	}
	if plan.SyncedAt != nil {
		if plan.YoungReceipts, err = LoadYoungReceipts(ctx, source); err != nil {
			return youngPlan{}, err
		}
	}
	return plan, nil
}
