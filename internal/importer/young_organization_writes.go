package importer

import (
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type youngOrgSource struct {
	EventID    int64     `gorm:"column:eventId;primaryKey;autoIncrement:false"`
	Role       string    `gorm:"column:role;primaryKey"`
	SourceID   string    `gorm:"column:sourceId;primaryKey"`
	ObservedAt time.Time `gorm:"column:sourceObservedAt"`
}

func (youngOrgSource) TableName() string { return "YoungEventOrganizationSource" }

type youngOrgMember struct {
	EventID  int64  `gorm:"column:eventId;primaryKey;autoIncrement:false"`
	Role     string `gorm:"column:role;primaryKey"`
	SourceID string `gorm:"column:organizationSourceId;primaryKey"`
}

func (youngOrgMember) TableName() string { return "YoungEventOrganizationMember" }

type youngOrganization struct {
	SourceID   string     `gorm:"column:sourceId;primaryKey"`
	Name       *string    `gorm:"column:name"`
	ObservedAt *time.Time `gorm:"column:nameObservedAt"`
	Hash       *string    `gorm:"column:nameSourceSha256"`
	YoungID    *string    `gorm:"column:nameSourceYoungId"`
}

func (youngOrganization) TableName() string { return "YoungOrganization" }

type observedRole struct {
	eventID int64
	role    string
}
type completeRoles map[observedRole]map[string]bool

// Keyset pagination remains stable when the callback deletes old rows.
func eachYoungLink(tx *gorm.DB, members bool, scope []int64, visit func([]youngOrgSource) error) error {
	var last *youngOrgSource
	model := any(&youngOrgSource{})
	column := `"sourceId"`
	if members {
		model = &youngOrgMember{}
		column = `"organizationSourceId"`
	}
	for {
		query := tx.Model(model).Select(`"eventId", role, ` + column + ` AS "sourceId"`).Order(`"eventId",role,` + column).Limit(1000)
		if scope != nil {
			query = query.Where(`"eventId" IN ?`, scope)
		}
		if last != nil {
			query = query.Where(`("eventId",role,`+column+`)>(?,?,?)`, last.EventID, last.Role, last.SourceID)
		}
		var page []youngOrgSource
		if err := query.Find(&page).Error; err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		if err := visit(page); err != nil {
			return err
		}
		if len(page) < 1000 {
			return nil
		}
		last = &page[len(page)-1]
	}
}

func pruneYoungLinks(tx *gorm.DB, members bool, scope []int64, complete completeRoles) error {
	if len(complete) == 0 {
		return nil
	}
	return eachYoungLink(tx, members, scope, func(page []youngOrgSource) error {
		var stale [][]any
		for _, row := range page {
			ids := complete[observedRole{row.EventID, row.Role}]
			if ids != nil && !ids[row.SourceID] {
				stale = append(stale, []any{row.EventID, row.Role, row.SourceID})
			}
		}
		for batch := range slices.Chunk(stale, 250) {
			var err error
			if members {
				err = tx.Where(`("eventId",role,"organizationSourceId") IN ?`, batch).Delete(&youngOrgMember{}).Error
			} else {
				err = tx.Where(`("eventId",role,"sourceId") IN ?`, batch).Delete(&youngOrgSource{}).Error
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// Absence means unknown. An explicitly complete, empty role is authoritative.
func writeYoungSources(tx *gorm.DB, events []activity, eventIDs map[string]int64, stamp time.Time) error {
	for batch := range slices.Chunk(events, 500) {
		scope := make([]int64, 0, len(batch))
		complete := completeRoles{}
		var incoming []youngOrgSource
		for _, build := range batch {
			id := eventIDs[build.YoungID]
			scope = append(scope, id)
			for _, role := range []string{"sponsor", "organizer", "organizing_unit"} {
				source := build.roles[role]
				if source == nil {
					continue
				}
				ids := map[string]bool{}
				if source.Complete {
					complete[observedRole{id, role}] = ids
				}
				for _, key := range source.IDs {
					if ids[key] {
						continue
					}
					ids[key] = true
					incoming = append(incoming, youngOrgSource{id, role, key, stamp})
				}
			}
		}
		if err := pruneYoungLinks(tx, false, scope, complete); err != nil {
			return err
		}
		if err := pruneYoungLinks(tx, true, scope, complete); err != nil {
			return err
		}
		for rows := range slices.Chunk(incoming, 500) {
			err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "eventId"}, {Name: "role"}, {Name: "sourceId"}},
				DoUpdates: clause.AssignmentColumns([]string{"sourceObservedAt"}),
				Where:     clause.Where{Exprs: []clause.Expression{gorm.Expr(`"YoungEventOrganizationSource"."sourceObservedAt" IS DISTINCT FROM EXCLUDED."sourceObservedAt"`)}},
			}).Create(&rows).Error
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func associateYoungSources(tx *gorm.DB, names map[string]YoungOrganizationName) error {
	ids := make(TextArray, 0, len(names))
	labels := make(TextArray, 0, len(names))
	observed := make(TextArray, 0, len(names))
	hashes := make(TextArray, 0, len(names))
	for id, name := range names {
		ids = append(ids, id)
		labels = append(labels, name.Name)
		observed = append(observed, name.ObservedAt.Format(time.RFC3339Nano))
		hashes = append(hashes, name.SHA256)
	}
	// Include links left by an older worker before canonical organizations existed.
	err := tx.Exec(`INSERT INTO "YoungOrganization" ("sourceId", name, "nameObservedAt", "nameSourceSha256")
SELECT missing."sourceId", evidence.name, evidence.observed, evidence.sha
FROM (
    SELECT DISTINCT source."sourceId"
    FROM "YoungEventOrganizationSource" AS source
    WHERE NOT EXISTS (
        SELECT 1 FROM "YoungOrganization" AS current
        WHERE current."sourceId" = source."sourceId"
    )
) AS missing
LEFT JOIN unnest(?::text[], ?::text[], ?::timestamp[], ?::text[]) AS evidence(id, name, observed, sha)
    ON evidence.id = missing."sourceId"
ON CONFLICT ("sourceId") DO NOTHING`, ids, labels, observed, hashes).Error
	if err != nil {
		return err
	}
	return tx.Exec(`INSERT INTO "YoungEventOrganizationMember" ("eventId", role, "organizationSourceId")
SELECT source."eventId", source.role, source."sourceId"
FROM "YoungEventOrganizationSource" AS source
WHERE NOT EXISTS (
    SELECT 1 FROM "YoungEventOrganizationMember" AS current
    WHERE current."eventId" = source."eventId" AND current.role = source.role
        AND current."organizationSourceId" = source."sourceId"
)
ON CONFLICT ("eventId", role, "organizationSourceId") DO NOTHING`).Error
}

type youngUnitName struct {
	name, event string
	conflict    bool
}

func observedUnits(events []activity) map[string]youngUnitName {
	names := map[string]youngUnitName{}
	for _, e := range events {
		unit := e.roles["organizing_unit"]
		if unit == nil || len(unit.IDs) == 0 || e.Department == nil {
			continue
		}
		key, name := unit.IDs[0], strings.TrimSpace(*e.Department)
		if key == "" || name == "" {
			continue
		}
		previous, ok := names[key]
		if previous.conflict {
			continue
		}
		if ok && previous.name != name {
			names[key] = youngUnitName{conflict: true}
			continue
		}
		if !ok || compareWire(e.YoungID, previous.event) < 0 {
			names[key] = youngUnitName{name, e.YoungID, false}
		}
	}
	return names
}

func syncYoungOrganizations(tx *gorm.DB, plan youngPlan, ids map[string]int64) error {
	stamp := *plan.SyncedAt
	if err := writeYoungSources(tx, plan.Events, ids, stamp); err != nil {
		return err
	}
	names := map[string]YoungOrganizationName{}
	for _, row := range plan.Names {
		names[row.SourceID] = row
	}
	if len(plan.Events) > 0 {
		if err := associateYoungSources(tx, names); err != nil {
			return err
		}
	}
	// A dictionary receipt outranks the label on an activity. Do not refresh
	// the timestamp of a mere repeat or publish an ambiguous unit label.
	units := observedUnits(plan.Events)
	keys := make([]string, 0, len(names)+len(units))
	for id := range names {
		keys = append(keys, id)
	}
	for id := range units {
		if _, ok := names[id]; !ok {
			keys = append(keys, id)
		}
	}
	slices.Sort(keys)
	for batch := range slices.Chunk(keys, 500) {
		var previous []youngOrganization
		if err := tx.Where(`"sourceId" IN ?`, batch).Find(&previous).Error; err != nil {
			return err
		}
		for _, row := range previous {
			if n, ok := names[row.SourceID]; ok {
				if row.Hash != nil && row.ObservedAt != nil && !row.ObservedAt.Before(n.ObservedAt) {
					continue
				}
				err := tx.Model(&row).Where(`"nameSourceSha256" IS NULL OR "nameObservedAt"<?`, n.ObservedAt).
					Updates(map[string]any{"name": n.Name, "nameObservedAt": n.ObservedAt, "nameSourceSha256": n.SHA256, "nameSourceYoungId": nil}).Error
				if err != nil {
					return err
				}
				continue
			}
			unit := units[row.SourceID]
			if row.Hash != nil || unit.conflict || (row.Name != nil && *row.Name == unit.name) || (row.ObservedAt != nil && !row.ObservedAt.Before(stamp)) {
				continue
			}
			err := tx.Model(&row).Where(`"nameSourceSha256" IS NULL AND ("nameObservedAt" IS NULL OR "nameObservedAt"<?)`, stamp).
				Updates(map[string]any{"name": unit.name, "nameObservedAt": stamp, "nameSourceYoungId": unit.event}).Error
			if err != nil {
				return err
			}
		}
	}
	return nil
}
