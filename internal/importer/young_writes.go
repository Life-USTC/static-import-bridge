package importer

import (
	"crypto/rand"
	"encoding/base32"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const youngObservationRevision = 11

type youngPlan struct {
	Events   []activity
	SyncedAt *time.Time
	YoungReceipts
}

type youngOrganizer struct {
	ID         string `gorm:"column:id;primaryKey"`
	Name       string `gorm:"column:name"`
	Normalized string `gorm:"column:normalizedName"`
}

func (youngOrganizer) TableName() string { return "YoungOrganizer" }

func organizerName(value *string) (name, normalized string) {
	if value == nil {
		return "", ""
	}
	// Match JavaScript NFKC, whitespace collapse and unlocalized lowercasing.
	parts := strings.FieldsFunc(norm.NFKC.String(*value), func(r rune) bool { return r == '\uFEFF' || r != '\u0085' && unicode.IsSpace(r) })
	name = strings.Join(parts, " ")
	return name, cases.Lower(language.Und).String(name)
}

// Organizer IDs are opaque strings. Never replace an existing ID, including
// the Prisma-created IDs referenced by subscriptions.
func organizerID() string {
	var raw [15]byte
	rand.Read(raw[:])
	return "c" + strings.ToLower(base32.StdEncoding.EncodeToString(raw[:]))
}
func upsertOrganizers(tx *gorm.DB, events []activity) (map[string]string, error) {
	labels := map[string]string{}
	for i := range events {
		name, key := organizerName(events[i].Organizer)
		if key != "" {
			labels[key] = name
		}
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	ids := make(map[string]string, len(keys))
	for batch := range slices.Chunk(keys, 500) {
		rows := make([]youngOrganizer, len(batch))
		for i, key := range batch {
			rows[i] = youngOrganizer{organizerID(), labels[key], key}
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error; err != nil {
			return nil, err
		}
		var stored []youngOrganizer
		if err := tx.Select("id", "normalizedName").Where(`"normalizedName" IN ?`, batch).Find(&stored).Error; err != nil {
			return nil, err
		}
		for _, row := range stored {
			ids[row.Normalized] = row.ID
		}
	}
	return ids, nil
}

func eventLists(row *activityRow) {
	for _, list := range []*TextArray{&row.UpstreamOrganizerIDs, &row.UpstreamSponsorIDs, &row.TagIDs, &row.SignupDepartmentIDs, &row.AllowedAttachmentTypes} {
		if *list == nil {
			*list = TextArray{}
		}
	}
}

func writeYoungEvents(tx *gorm.DB, plan youngPlan) (map[string]int64, error) {
	organizers, err := upsertOrganizers(tx, plan.Events)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]int64, len(plan.Events))
	observed := make(TextArray, 0, len(plan.Events))
	for batch := range slices.Chunk(plan.Events, 500) {
		rows := make([]activityRow, len(batch))
		for i, build := range batch {
			row := build.activityRow
			row.LastSeenAt = plan.SyncedAt
			row.SourceMissing = false
			row.OrganizerID = nil
			if _, key := organizerName(row.Organizer); key != "" {
				id, ok := organizers[key]
				if !ok {
					return nil, errors.New("missing Young organizer")
				}
				row.OrganizerID = &id
			}
			eventLists(&row)
			rows[i] = row
			observed = append(observed, row.YoungID)
		}
		err = tx.Clauses(
			clause.OnConflict{Columns: []clause.Column{{Name: "youngId"}}, UpdateAll: true},
			clause.Returning{Columns: []clause.Column{{Name: "id"}, {Name: "youngId"}}},
		).Create(&rows).Error
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.ID == 0 {
				return nil, errors.New("missing Young event identity")
			}
			ids[row.YoungID] = row.ID
		}
	}
	// Preserve the last observed fields and subscriptions even when an event
	// drops out of a complete source generation.
	err = tx.Model(&activityRow{}).Where(`(NOT "sourceMissing" OR "isActive") AND NOT ("youngId" = ANY (?::text[]))`, observed).
		Updates(map[string]any{"sourceMissing": true, "isActive": false}).Error
	return ids, err
}

func writeYoungObservations(tx *gorm.DB, observations []YoungObservation) error {
	// The retention boundary is evaluated by the database in the same statement
	// as the write. Equal or older observations cannot replace a newer payload.
	for batch := range slices.Chunk(observations, 500) {
		values := make([]string, len(batch))
		args := make([]any, 0, len(batch)*5)
		for i, r := range batch {
			values[i] = "(?::text,?::text,?::text,?::timestamptz,?::jsonb)"
			args = append(args, r.YoungID, r.Source, r.SourceEndpoint, r.ObservedAt, r.Payload)
		}
		err := tx.Exec(`INSERT INTO "YoungEventObservation" AS current ("eventId",source,"sourceEndpoint","observedAt",payload)
   SELECT event.id, item.source, item.endpoint, item.observed, item.payload
   FROM (VALUES `+strings.Join(values, ",")+`) AS item(young_id,source,endpoint,observed,payload)
   LEFT JOIN "YoungEvent" AS event ON event."youngId"=item.young_id
   WHERE item.observed>=statement_timestamp()-interval '720 hours'
   ON CONFLICT ("eventId",source) DO UPDATE SET
     "sourceEndpoint"=EXCLUDED."sourceEndpoint",
     "observedAt"=EXCLUDED."observedAt",
     payload=CASE WHEN current.payload=EXCLUDED.payload THEN current.payload ELSE EXCLUDED.payload END
   WHERE current."observedAt"<EXCLUDED."observedAt"`, args...).Error
		if err != nil {
			return err
		}
	}
	return nil
}

// The source has its own clock. Advancing another dataset does not authorize
// replacing Young data or retiring a previously observed activity.
func syncYoung(tx *gorm.DB, plan youngPlan) (*time.Time, error) {
	if plan.SyncedAt == nil || plan.Events == nil {
		return nil, nil
	}
	var current State
	err := tx.First(&current, "id = ?", "global").Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if current.YoungSyncedAt != nil && !plan.SyncedAt.After(*current.YoungSyncedAt) {
		if plan.SyncedAt.Equal(*current.YoungSyncedAt) && current.Revision < youngObservationRevision {
			return nil, writeYoungObservations(tx, plan.Observations)
		}
		return nil, nil
	}
	ids, err := writeYoungEvents(tx, plan)
	if err != nil {
		return nil, err
	}
	if err = syncYoungOrganizations(tx, plan, ids); err != nil {
		return nil, err
	}
	if err = writeYoungObservations(tx, plan.Observations); err != nil {
		return nil, err
	}
	return plan.SyncedAt, nil
}
