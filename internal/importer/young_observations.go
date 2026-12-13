package importer

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

type youngKey struct {
	fetch int64
	id    string
}

var youngModuleLabels = map[string]string{"d": "德育", "z": "智育", "t": "体育", "m": "美育", "l": "劳育"}

func youngUnit(v any) *membership {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	if s == "" {
		return &membership{IDs: []string{}, Complete: true}
	}
	if name := strings.TrimSpace(s); name != "" {
		return &membership{IDs: []string{name}, Complete: true}
	}
	return nil
}
func youngObservedIDs(v *membership) TextArray {
	if v == nil {
		return nil
	}
	return TextArray(v.IDs)
}
func decodeObserved(row snapshot.Row) (snapshot.Row, string, string, error) {
	id, okID := row["young_id"].(string)
	s, okData := row["payload_json"].(string)
	var item snapshot.Row
	if !okID || !okData || id == "" || json.Unmarshal([]byte(s), &item) != nil || item == nil {
		return nil, "", "", errors.New("invalid Young observation")
	}
	return item, id, s, nil
}

func loadYoungPayloads(ctx context.Context, source *snapshot.Database) (map[youngKey]string, error) {
	const table = "young_event_payloads"
	if ok, err := source.HasTable(ctx, table); !ok || err != nil {
		return nil, err
	}
	payloads := map[youngKey]string{}
	err := source.Each(ctx, table, func(row snapshot.Row) error {
		data, id, raw, err := decodeObserved(row)
		if err != nil {
			return err
		}
		fetch, ok := youngPosition(row["fetch_id"])
		key := youngKey{fetch, id}
		if !ok || fetch == 0 || payloads[key] != "" {
			return errors.New("invalid or duplicate Young source payload identity")
		}
		switch data["id"].(type) {
		case string, float64:
		default:
			return errors.New("invalid Young source payload ID")
		}
		if youngText(data["id"]) != id {
			return errors.New("Young source payload does not match its event")
		}
		payloads[key] = raw
		return nil
	})
	return payloads, err
}

func buildObservedYoung(data snapshot.Row, raw string, active bool) (activity, error) {
	if youngText(data["id"]) == "" {
		return activity{}, errors.New("missing Young observed activity id")
	}
	var places []venue
	if dto, ok := data["itemPlaceDTO"].(map[string]any); ok {
		places = []venue{}
		rows, _ := dto["places"].([]any)
		for _, v := range rows {
			if row, ok := v.(map[string]any); ok {
				places = addVenue(places, row)
			}
		}
	}
	item := mapActivity(data, active, raw, places, nil)
	item.UpstreamOrganizerIDs = youngObservedIDs(item.roles["organizer"])
	item.UpstreamSponsorIDs = youngObservedIDs(item.roles["sponsor"])
	return item, nil
}

func appendYoungHistory(ctx context.Context, source *snapshot.Database, synced string, merged map[string]activity, order *[]string) error {
	const series = "young_student_series_items"
	const title = "young_student_title_history"
	if exists, err := source.HasTable(ctx, series); err != nil {
		return err
	} else if exists {
		latest := map[string]string{}
		selected := map[string]activity{}
		err = source.Each(ctx, series, func(row snapshot.Row) error {
			data, id, raw, err := decodeObserved(row)
			if err != nil {
				return err
			}
			parent, pok := row["parent_id"].(string)
			stamp, sok := row["observed_at"].(string)
			if !pok || !sok || data["id"] != id || data["pid"] != parent || parent == id {
				return errors.New("invalid Young series observation")
			}
			if _, seen := merged[id]; seen || latest[id] >= stamp {
				return nil
			}
			isActive := stamp == synced && merged[parent].IsActive && youngText(data["itemStatus"]) == "26" && youngText(data["applyStatus"]) == "26"
			item, err := buildObservedYoung(data, raw, isActive)
			if err != nil {
				return err
			}
			if _, seen := latest[id]; !seen {
				*order = append(*order, id)
			}
			latest[id] = stamp
			selected[id] = item
			return nil
		})
		if err != nil {
			return err
		}
		for id, item := range selected {
			merged[id] = item
		}
	}
	if exists, err := source.HasTable(ctx, title); err != nil || !exists {
		return err
	}
	return source.Each(ctx, title, func(row snapshot.Row) error {
		data, id, raw, err := decodeObserved(row)
		if err != nil {
			return err
		}
		if data["id"] != id {
			return errors.New("invalid Young title history observation")
		}
		if _, exists := merged[id]; exists {
			return nil
		}
		item, err := buildObservedYoung(data, raw, false)
		if err != nil {
			return err
		}
		*order = append(*order, id)
		merged[id] = item
		return nil
	})
}

// JavaScript String() joins array members with commas and uses decimal notation
// for many source numbers that fmt.Sprint renders in scientific notation.
func youngString(v any) string {
	switch val := v.(type) {
	case []any:
		parts := make([]string, len(val))
		for i, x := range val {
			parts[i] = youngString(x)
		}
		return strings.Join(parts, ",")
	case []string:
		return strings.Join(val, ",")
	case map[string]any:
		return "[object Object]"
	case float64:
		encoded, _ := encodeProfileJSON(val)
		return encoded
	case string:
		return val
	default:
		return text(v)
	}
}
func youngText(v any) string { return strings.TrimSpace(youngString(v)) }
func youngOptionalText(v any) *string {
	if s := youngText(v); s != "" {
		return &s
	}
	return nil
}
