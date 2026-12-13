package importer

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

const youngReceiptFixture = `
CREATE TABLE upstream_fetches (id INTEGER PRIMARY KEY,source,ok,url,fetched_at,context);
INSERT INTO upstream_fetches VALUES
 (1,'young_mobile_item_enrolment_list',1,'https://young.ustc.edu.cn/login/wisdom-group-learning-bg/mobile/item/enrolmentList?offset=3','2026-12-01T09:10:00+08:00',NULL),
 (2,'young_mobile_item_end_list',1,'https://young.ustc.edu.cn/login/wisdom-group-learning-bg/mobile/item/endList','2026-12-01T01:11:00Z',NULL),
 (3,'young_student_series_items',1,'https://young.ustc.edu.cn/login/wisdom-group-learning-bg/item/scItem/selectSignChirdItem','2026-12-01T01:12:00.123800Z',NULL),
 (4,'young_student_title_history',1,'https://young.ustc.edu.cn/login/wisdom-group-learning-bg/mobile/item/endList','2026-12-01T01:13:00Z',NULL),
 (5,'young_referenced_organization_names',1,NULL,'2026-12-01T01:14:00Z','observed_at=2026-11-25T10:00:00+08:00&response_sha256=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'),
 (6,'unrelated',0,NULL,NULL,NULL);
CREATE TABLE young_event_payloads (young_id,fetch_id,payload_json);
INSERT INTO young_event_payloads VALUES
 ('001',1,'{"id":"001","enabled":true}'),('001',2,'{"id":"001","enabled":false}'),
 ('no-fetch',99,'{}');
CREATE TABLE young_student_series_items (young_id,fetch_id,payload_json);
INSERT INTO young_student_series_items VALUES ('002',3,'{"id":"002","parent":"001"}');
CREATE TABLE young_student_title_history (young_id,fetch_id,payload_json);
INSERT INTO young_student_title_history VALUES ('003',4,'{"id":"003"}');
CREATE TABLE young_referenced_organization_names (id,title,fetch_id);
INSERT INTO young_referenced_organization_names VALUES ('0004','校内组织',5);
`

func youngReceiptDB(t *testing.T, mutation string) *snapshot.Database {
	t.Helper()
	path := filepath.Join(t.TempDir(), "young.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(youngReceiptFixture + mutation); err != nil {
		t.Fatal(err)
	}
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { source.Close() })
	return source
}

func TestYoungReceiptSources(t *testing.T) {
	source := youngReceiptDB(t, "")
	got, err := LoadYoungReceipts(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	stamp := func(minutes, millis int) time.Time {
		return time.Date(2026, 12, 1, 1, minutes, 0, millis*int(time.Millisecond), time.UTC)
	}
	const api = "https://young.ustc.edu.cn/login/wisdom-group-learning-bg"
	want := []YoungObservation{
		{"001", "active", api + "/mobile/item/enrolmentList", stamp(10, 0), `{"id":"001","enabled":true}`},
		{"001", "ended", api + "/mobile/item/endList", stamp(11, 0), `{"id":"001","enabled":false}`},
		{"002", "series", api + "/item/scItem/selectSignChirdItem", stamp(12, 123), `{"id":"002","parent":"001"}`},
		{"003", "title-search", api + "/mobile/item/endList", stamp(13, 0), `{"id":"003"}`},
	}
	if !slices.Equal(got.Observations, want) {
		t.Fatalf("observations = %+v", got.Observations)
	}
	name := YoungOrganizationName{"0004", "校内组织", time.Date(2026, 11, 25, 2, 0, 0, 0, time.UTC), strings.Repeat("a", 64)}
	if !slices.Equal(got.Names, []YoungOrganizationName{name}) {
		t.Fatalf("names = %+v", got.Names)
	}
}

func TestYoungReceiptLatestPerEventAndSource(t *testing.T) {
	source := youngReceiptDB(t, `
INSERT INTO upstream_fetches SELECT 7,source,ok,url,'2026-12-01T01:10:01.123234Z',context FROM upstream_fetches WHERE id=1;
INSERT INTO upstream_fetches SELECT 8,source,ok,url,'2026-12-01T01:10:01.123789Z',context FROM upstream_fetches WHERE id=1;
INSERT INTO young_event_payloads VALUES ('001',7,'{"id":"001","new":true}'),('001',8,'{"id":"001","tie":true}'),('001',1,'{"id":"001"}');
UPDATE upstream_fetches SET context=replace(context,'+','%2B') WHERE id=5;
`)
	got, err := LoadYoungReceipts(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Observations) != 4 || got.Observations[0].Payload != `{"id":"001","new":true}` || got.Observations[1].Source != "ended" {
		t.Fatalf("observations = %+v", got.Observations)
	}
	if len(got.Names) != 1 || got.Names[0].ObservedAt.Hour() != 2 {
		t.Fatalf("names = %+v", got.Names)
	}
}

func TestYoungReceiptPartialArchive(t *testing.T) {
	source := youngReceiptDB(t, `
DROP TABLE young_student_series_items;
DROP TABLE young_referenced_organization_names;
UPDATE upstream_fetches SET url=replace(url,'.cn/','.cn:443/') WHERE id=1;
UPDATE upstream_fetches SET fetched_at='2026-12-01T09:10+08:00' WHERE id=1;
`)
	got, err := LoadYoungReceipts(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Observations) != 3 || got.Observations[0].ObservedAt.Hour() != 1 || len(got.Names) != 0 {
		t.Fatalf("partial archive returned %+v", got)
	}
}

func TestYoungReceiptCompatibility(t *testing.T) {
	source := youngReceiptDB(t, "DROP TABLE upstream_fetches; DROP TABLE young_referenced_organization_names;")
	got, err := LoadYoungReceipts(t.Context(), source)
	if err != nil || len(got.Observations) != 0 || len(got.Names) != 0 {
		t.Fatalf("legacy receipt result = %+v, %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := LoadYoungReceipts(ctx, source); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled load = %v", err)
	}
}

func TestYoungReceiptRejectsInvalidProvenance(t *testing.T) {
	for name, mutation := range map[string]string{
		"wrong source":               "UPDATE young_event_payloads SET fetch_id=4 WHERE fetch_id=1",
		"unrelated source":           "UPDATE young_student_series_items SET fetch_id=6",
		"unknown source":             "UPDATE upstream_fetches SET source='unknown' WHERE id=4",
		"failed request":             "UPDATE upstream_fetches SET ok=0 WHERE id=2",
		"text success":               "UPDATE upstream_fetches SET ok='1' WHERE id=3",
		"bad endpoint":               "UPDATE upstream_fetches SET url=replace(url,'endList','other') WHERE id=2",
		"different host":             "UPDATE upstream_fetches SET url=replace(url,'young.ustc.edu.cn','example.org') WHERE id=4",
		"nondefault port":            "UPDATE upstream_fetches SET url=replace(url,'.cn/','.cn:8443/') WHERE id=1",
		"user info":                  "UPDATE upstream_fetches SET url=replace(url,'https://','https://redact@example.org@') WHERE id=1",
		"missing offset":             "UPDATE upstream_fetches SET fetched_at='2026-11-25T12:00:00' WHERE id=1",
		"invalid month":              "UPDATE upstream_fetches SET fetched_at='2026-15-25T12:00:00Z' WHERE id=1",
		"invalid offset":             "UPDATE upstream_fetches SET fetched_at='2026-11-25T12:00:00+24:00' WHERE id=1",
		"invalid payload type":       "UPDATE young_student_series_items SET payload_json=NULL",
		"no dictionary fetches":      "DROP TABLE upstream_fetches",
		"wrong dictionary source":    "UPDATE young_referenced_organization_names SET fetch_id=2",
		"missing dictionary receipt": "UPDATE young_referenced_organization_names SET fetch_id=99",
		"duplicate dictionary id":    "INSERT INTO young_referenced_organization_names SELECT * FROM young_referenced_organization_names",
		"blank name":                 "UPDATE young_referenced_organization_names SET title='   '",
		"malformed first stamp":      "UPDATE upstream_fetches SET context='observed_at=%XX&'||context WHERE id=5",
		"missing name context":       "UPDATE upstream_fetches SET context=NULL WHERE id=5",
		"bad hash":                   "UPDATE upstream_fetches SET context=replace(context,'aaaaaaaa','AAAA') WHERE id=5",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := LoadYoungReceipts(t.Context(), youngReceiptDB(t, mutation))
			if err == nil || len(got.Names) != 0 || len(got.Observations) != 0 {
				t.Fatalf("accepted invalid receipt or returned partial results: %+v, %v", got, err)
			}
			if strings.Contains(err.Error(), "redact") || strings.Contains(err.Error(), "offset=3") {
				t.Fatal("error exposed request data")
			}
		})
	}
}
