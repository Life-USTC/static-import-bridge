package importer

import (
	"context"
	"errors"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

const (
	activeList = "young_mobile_item_enrolment_list_result_records"
	endedList  = "young_mobile_item_end_list_result_records"
)

// Only a full source with both lists and a time-zone-qualified timestamp can
// change availability. Unrelated snapshot generations retain prior evidence.
func YoungSnapshotSyncedAt(ctx context.Context, db *snapshot.Database, metadata map[string]string) (*time.Time, error) {
	t, ok := youngReceiptTime(metadata["young_events_synced_at"])
	if metadata["young_events_mode"] != "full" || !ok {
		return nil, nil
	}
	for _, table := range []string{endedList, activeList} {
		if present, err := db.HasTable(ctx, table); err != nil || !present {
			return nil, err
		}
	}
	return &t, nil
}

// Read the lists in stable source order. An active listing supersedes an
// ended listing, while a history-only activity can never replace either.
func LoadYoungEvents(ctx context.Context, db *snapshot.Database, metadata map[string]string) ([]activity, error) {
	if _, present := metadata["young_events_mode"]; !present {
		return nil, nil
	}
	originals, err := loadYoungPayloads(ctx, db)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]activity, len(originals))
	order := make([]string, 0, len(originals))
	for _, table := range []string{endedList, activeList} {
		exists, err := db.HasTable(ctx, table)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		children, err := activityDetails(ctx, db, table)
		if err != nil {
			return nil, err
		}
		var fields []string
		if originals == nil {
			if fields, err = db.Fields(ctx, table); err != nil {
				return nil, err
			}
		}
		err = db.Each(ctx, table, func(row snapshot.Row) error {
			id := youngText(row["id"])
			var raw string
			if originals != nil {
				fetch, ok := youngPosition(row["fetch_id"])
				key := youngKey{fetch, id}
				raw = originals[key]
				if !ok || fetch == 0 || id == "" || raw == "" {
					return errors.New("no Young payload for listed activity")
				}
				delete(originals, key)
			}
			if id == "" {
				return nil
			}
			var details activityChildren
			if store, ok := integer(row["store_id"]); ok && children[store] != nil {
				details = *children[store]
			}
			value, err := details.mapRow(row, fields, table == activeList, raw)
			if err != nil {
				return err
			}
			if _, exists := byID[id]; !exists {
				order = append(order, id)
			}
			byID[id] = value
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(originals) != 0 {
		return nil, errors.New("unmatched Young source payload")
	}
	if err := appendYoungHistory(ctx, db, metadata["young_events_synced_at"], byID, &order); err != nil {
		return nil, err
	}
	result := make([]activity, len(order))
	for i, id := range order {
		result[i] = byID[id]
	}
	return result, nil
}
