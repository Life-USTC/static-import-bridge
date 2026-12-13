package integration

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

const youngURL = "https://young.ustc.edu.cn/login/wisdom-group-learning-bg"

func createSnapshot(t *testing.T, path string, f facts, stamp time.Time) {
	t.Helper()
	db := database(t, "sqlite3", path)
	fixture, err := os.ReadFile("../fixtures/static-loader-snapshot.sql")
	must(t, err)
	execute(t, db, string(fixture))
	execute(t, db, fmt.Sprintf(`
      INSERT INTO metadata VALUES('young_events_mode','full');
      INSERT INTO metadata VALUES('young_events_synced_at','%[1]s');
      ALTER TABLE upstream_fetches ADD COLUMN url TEXT;
      ALTER TABLE upstream_fetches ADD COLUMN fetched_at TEXT;
      INSERT INTO upstream_fetches (id, source, ok, url, fetched_at) VALUES
        (5,'young_mobile_item_enrolment_list',1,'%[3]s/mobile/item/enrolmentList?pageNo=1','%[1]s'),
        (6,'young_mobile_item_end_list',1,'%[3]s/mobile/item/endList?pageNo=1','%[1]s'),
        (7,'young_student_series_items',1,'%[3]s/item/scItem/selectSignChirdItem?pid=fixture-young','%[1]s'),
        (8,'young_student_title_history',1,'%[3]s/mobile/item/endList?itemName=%%25','%[1]s'),
        (9,'young_student_series_items',1,'%[3]s/item/scItem/selectSignChirdItem?pid=fixture-young','%[2]s');
      CREATE TABLE young_mobile_item_enrolment_list_result_records
        (store_id INTEGER, fetch_id INTEGER, id TEXT, itemLimitNum TEXT, module TEXT, module_dictText TEXT);
      CREATE TABLE young_mobile_item_end_list_result_records
        (store_id INTEGER, fetch_id INTEGER, id TEXT, module TEXT, module_dictText TEXT);
      CREATE TABLE young_event_payloads (fetch_id INTEGER, young_id TEXT, payload_json TEXT);
      INSERT INTO young_mobile_item_enrolment_list_result_records VALUES(1,5,'fixture-young','8','d','德');
      INSERT INTO young_mobile_item_end_list_result_records VALUES(2,6,'fixture-young','l','劳');
      INSERT INTO young_event_payloads VALUES(5,'fixture-young',
        '{"id":"fixture-young","module":"d","module_dictText":"德","canSubmitWork":false,"itemLimitNum":8,"nested":{"values":[]},"bigIdentifier":1296303965593841666}'),
        (6,'fixture-young','{"id":"fixture-young","module":"l","module_dictText":"劳","itemName":"From ended list"}');
      CREATE TABLE young_student_series_items
        (parent_id TEXT, young_id TEXT, payload_json TEXT, observed_at TEXT, fetch_id INTEGER);
      INSERT INTO young_student_series_items VALUES
        ('fixture-young','fixture-expired','{"id":"fixture-expired","pid":"fixture-young"}','%[2]s',9);
      INSERT INTO jw_ws_schedule_table_datum_result_scheduleList
        VALUES(42,401,101,701,301,301,'Fixture teacher','2025-09-08',1,945,945,2,0);
      CREATE TABLE young_student_title_history (young_id TEXT, payload_json TEXT, fetch_id INTEGER);
      INSERT INTO young_student_title_history VALUES('fixture-title-history',
        '{"id":"fixture-title-history","itemName":"Title search only","itemStatus":34,"applyStatus":28,"module":"z"}',8);`,
		stamp.Format(time.RFC3339Nano), stamp.AddDate(0, 0, -31).Format(time.RFC3339Nano), youngURL))
	payload, err := json.Marshal(f.Session)
	must(t, err)
	execute(t, db, `INSERT INTO young_student_series_items VALUES(?,?,?,?,7)`,
		f.Session["pid"], f.Session["id"], string(payload), stamp.Format(time.RFC3339Nano))
	f.checkSnapshot(t, db, string(payload))
	// Include 8,000 mapped sections spanning multiple batches. An individual
	// generation updates their credits so a no-op cannot satisfy the test.
	execute(t, db, `UPDATE metadata SET value='10000' WHERE key='jw_schedule_chunk_size';
        CREATE TEMP TABLE seq AS WITH RECURSIVE numbers(n) AS
        (VALUES(1000) UNION ALL SELECT n+1 FROM numbers WHERE n<8999) SELECT n FROM numbers;
        INSERT INTO catalog_teach_lesson_list_for_teach SELECT n,n,401,'S'||n,2,32 FROM seq;
        INSERT INTO catalog_teach_lesson_list_for_teach_course SELECT n,n,'C'||n,printf('%08192d',n) FROM seq;
        INSERT INTO jw_ws_schedule_table_datum_result_lessonList SELECT n,n,401,27,32,20,30 FROM seq;`)
	must(t, db.Close())
}

type publication struct {
	generated, sha       string
	manifest, compressed []byte
	size                 int
}

func publish(t *testing.T, path string, stamp time.Time, number int) *publication {
	t.Helper()
	generated := stamp.Add(time.Duration(number) * time.Second).Format(time.RFC3339Nano)
	db := database(t, "sqlite3", path)
	execute(t, db, `UPDATE metadata SET value=? WHERE key='generated_at'`, generated)
	execute(t, db, `UPDATE catalog_teach_lesson_list_for_teach SET credits=? WHERE id>=1000`, number)
	must(t, db.Close())
	raw, err := os.ReadFile(path)
	must(t, err)
	var archive bytes.Buffer
	z := gzip.NewWriter(&archive)
	_, err = z.Write(raw)
	must(t, err)
	must(t, z.Close())
	sha := fmt.Sprintf("%x", sha256.Sum256(raw))
	manifest, err := json.Marshal(row{"manifestVersion": 1, "snapshotSchemaVersion": "6", "generatedAt": generated, "health": "complete",
		"sourceAvailability": row{"unavailableCurriculumSemesterJwIds": []int{}, "unavailableExamSemesterJwIds": []int{}},
		"snapshot":           row{"sha256": sha, "size": len(raw)},
		"compressedSnapshot": row{"url": "snapshot.sqlite.gz", "sha256": fmt.Sprintf("%x", sha256.Sum256(archive.Bytes())), "size": archive.Len()}})
	must(t, err)
	return &publication{generated, sha, manifest, archive.Bytes(), len(raw)}
}

type publisher struct {
	current           atomic.Pointer[publication]
	accept            atomic.Bool
	downloads, purges atomic.Int32
}

func (p *publisher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/snapshot-manifest.json":
		w.Header().Set("Content-Type", "application/json")
		w.Write(p.current.Load().manifest)
	case "/snapshot.sqlite.gz":
		p.downloads.Add(1)
		w.Write(p.current.Load().compressed)
	case "/_internal/edge-cache/purge":
		if r.Method != "POST" || r.Header.Get("X-Edge-Cache-Purge-Secret") != "fixture" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if !p.accept.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		p.purges.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"purged":["catalog"]}`))
	default:
		http.NotFound(w, r)
	}
}

func (p *publisher) enqueue(t *testing.T, queue *sql.DB, id, manifestURL string) {
	t.Helper()
	cur := p.current.Load()
	execute(t, queue, `INSERT INTO deliveries(id,manifest_url,snapshot_sha256,generated_at,status,created_at,updated_at)
        VALUES (?,?,?,?,'pending',1,1)`, id, manifestURL, cur.sha, cur.generated)
}
