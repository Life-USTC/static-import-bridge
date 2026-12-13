package importer

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

const (
	youngNamesTable   = "young_referenced_organization_names"
	youngPayloadTable = "young_event_payloads"
	youngSeriesTable  = "young_student_series_items"
	youngTitlesTable  = "young_student_title_history"
	youngHost         = "young.ustc.edu.cn"
	youngOrigin       = "https://" + youngHost
	youngAPI          = "/login/wisdom-group-learning-bg"
)

type YoungObservation struct {
	YoungID        string
	Source         string
	SourceEndpoint string
	ObservedAt     time.Time
	Payload        string
}

type YoungOrganizationName struct {
	SourceID   string
	Name       string
	ObservedAt time.Time
	SHA256     string
}

type YoungReceipts struct {
	Observations []YoungObservation
	Names        []YoungOrganizationName
}

type youngReceipt struct {
	table      string
	source     string
	endpoint   string
	observedAt time.Time
	sha256     string
}

var youngReceiptZone = regexp.MustCompile(`(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$`)

// A source receipt needs an explicit offset. The importer compares JavaScript
// dates at millisecond precision even when the upstream clock is finer.
func youngReceiptTime(value string) (time.Time, bool) {
	if !youngReceiptZone.MatchString(value) {
		return time.Time{}, false
	}
	value = strings.Replace(value, " ", "T", 1)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04Z07:00"} {
		if t, err := time.Parse(layout, value); err == nil {
			return t.UTC().Truncate(time.Millisecond), true
		}
	}
	return time.Time{}, false
}

// Static keeps a literal plus in its UTC offset. PathUnescape preserves that
// plus and also accepts a percent-encoded offset. As in URLSearchParams, only
// the first occurrence of each field can supply evidence for a name.
func youngNameContext(raw, field string) string {
	for part := range strings.SplitSeq(strings.TrimPrefix(raw, "?"), "&") {
		k, v, _ := strings.Cut(part, "=")
		if key, err := url.PathUnescape(k); err == nil && key == field {
			value, err := url.PathUnescape(v)
			if err != nil {
				return ""
			}
			return value
		}
	}
	return ""
}

// Return an empty receipt for invalid or unrelated fetches. A referenced
// invalid fetch fails the import, whereas an absent one is legal on older
// event snapshots. Never retain query parameters or raw URLs in errors.
func youngFetchReceipt(row snapshot.Row) youngReceipt {
	if row["ok"] != int64(1) && row["ok"] != float64(1) {
		return youngReceipt{}
	}
	var receipt youngReceipt
	var path string
	switch row["source"] {
	case youngNamesTable:
		raw, _ := row["context"].(string)
		stamp, ok := youngReceiptTime(youngNameContext(raw, "observed_at"))
		hash := youngNameContext(raw, "response_sha256")
		if !ok || !digest.MatchString(hash) {
			return youngReceipt{}
		}
		return youngReceipt{table: youngNamesTable, observedAt: stamp, sha256: hash}
	case "young_mobile_item_enrolment_list":
		receipt.table, receipt.source, path = youngPayloadTable, "active", "/mobile/item/enrolmentList"
	case "young_mobile_item_end_list":
		receipt.table, receipt.source, path = youngPayloadTable, "ended", "/mobile/item/endList"
	case youngSeriesTable:
		receipt.table, receipt.source, path = youngSeriesTable, "series", "/item/scItem/selectSignChirdItem"
	case youngTitlesTable:
		receipt.table, receipt.source, path = youngTitlesTable, "title-search", "/mobile/item/endList"
	default:
		return youngReceipt{}
	}
	raw, _ := row["url"].(string)
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Scheme != "https" || !strings.EqualFold(endpoint.Hostname(), youngHost) ||
		endpoint.User != nil || (endpoint.Port() != "" && endpoint.Port() != "443") || endpoint.EscapedPath() != youngAPI+path {
		return youngReceipt{}
	}
	fetchedAt, _ := row["fetched_at"].(string)
	stamp, ok := youngReceiptTime(fetchedAt)
	if !ok {
		return youngReceipt{}
	}
	receipt.observedAt = stamp
	receipt.endpoint = youngOrigin + youngAPI + path
	return receipt
}

// LoadYoungReceipts runs after event identity and payload validation. Only
// complete Young generations should call it. Read each fetch once, including
// organization-name receipts reused from earlier Young generations.
func LoadYoungReceipts(ctx context.Context, source *snapshot.Database) (YoungReceipts, error) {
	var result YoungReceipts
	fetches := map[int64]youngReceipt{}
	exists, err := source.HasTable(ctx, "upstream_fetches")
	if err != nil {
		return result, err
	}
	if exists {
		err = source.Each(ctx, "upstream_fetches", func(row snapshot.Row) error {
			id, ok := row["id"].(int64)
			if !ok {
				return errors.New("invalid upstream fetch ID")
			}
			fetches[id] = youngFetchReceipt(row)
			return nil
		})
		if err != nil {
			return result, err
		}
		result.Observations, err = loadYoungObservations(ctx, source, fetches)
		if err != nil {
			return YoungReceipts{}, err
		}
	}
	names, err := source.HasTable(ctx, youngNamesTable)
	if err != nil {
		return YoungReceipts{}, err
	}
	if !names {
		return result, nil
	}
	if !exists {
		return YoungReceipts{}, errors.New("missing Young organization name provenance")
	}
	seen := map[string]bool{}
	err = source.Each(ctx, youngNamesTable, func(row snapshot.Row) error {
		id, _ := row["id"].(string)
		title, _ := row["title"].(string)
		fetchID, ok := row["fetch_id"].(int64)
		receipt := fetches[fetchID]
		if id == "" || seen[id] || strings.TrimSpace(title) == "" || !ok || receipt.table != youngNamesTable {
			return errors.New("invalid Young organization name or source observation")
		}
		seen[id] = true
		result.Names = append(result.Names, YoungOrganizationName{
			SourceID: id, Name: title, ObservedAt: receipt.observedAt, SHA256: receipt.sha256,
		})
		return nil
	})
	if err != nil {
		return YoungReceipts{}, err
	}
	return result, nil
}

func loadYoungObservations(ctx context.Context, source *snapshot.Database, fetches map[int64]youngReceipt) ([]YoungObservation, error) {
	type key struct{ source, id string }
	index := map[key]int{}
	var observations []YoungObservation
	for _, table := range []string{youngPayloadTable, youngSeriesTable, youngTitlesTable} {
		exists, err := source.HasTable(ctx, table)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		err = source.Each(ctx, table, func(row snapshot.Row) error {
			fetchID, valid := row["fetch_id"].(int64)
			receipt, found := fetches[fetchID]
			if !valid || !found {
				return nil
			}
			if receipt.table != table {
				return errors.New("invalid Young observation provenance")
			}
			id, hasID := row["young_id"].(string)
			payload, hasPayload := row["payload_json"].(string)
			if !hasID || !hasPayload {
				return errors.New("invalid Young observation payload")
			}
			// Retain first-seen order and the first payload on timestamp ties.
			k := key{receipt.source, id}
			i, seen := index[k]
			if seen && !receipt.observedAt.After(observations[i].ObservedAt) {
				return nil
			}
			observation := YoungObservation{
				YoungID: id, Source: receipt.source, SourceEndpoint: receipt.endpoint,
				ObservedAt: receipt.observedAt, Payload: payload,
			}
			if seen {
				observations[i] = observation
			} else {
				index[k] = len(observations)
				observations = append(observations, observation)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return observations, nil
}
