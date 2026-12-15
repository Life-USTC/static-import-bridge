package integration

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestWorker exercises the image binary in a separate process, against a
// freshly migrated Server database. All owner-side writes are fixture setup.
func TestWorker(t *testing.T) {
	binary := os.Getenv("BRIDGE_TEST_WORKER_PATH")
	if binary == "" {
		t.Skip("set BRIDGE_TEST_WORKER_PATH to run the release pipeline")
	}
	if os.Getenv("BRIDGE_TEST_OWNER_DATABASE_URL") == "" || os.Getenv("BRIDGE_TEST_DATABASE_URL") == "" {
		t.Fatal("the pipeline needs separate owner and restricted test connections")
	}
	owner := database(t, "pgx", os.Getenv("BRIDGE_TEST_OWNER_DATABASE_URL"))
	restricted := database(t, "pgx", os.Getenv("BRIDGE_TEST_DATABASE_URL"))
	dbName := scalar[string](t, owner, "select current_database()")
	if scalar[string](t, restricted, "select current_database()") != dbName ||
		!scalar[bool](t, restricted, "select current_user='life_ustc_importer'") ||
		scalar[bool](t, owner, `SELECT EXISTS (SELECT FROM "StaticImportState") OR EXISTS (SELECT FROM "Section")`) {
		t.Fatal("expected a fresh disposable database and its restricted importer role")
	}
	root := t.TempDir()
	path := filepath.Join(root, "snapshot.sqlite")
	f := sourceFacts(t)
	stamp := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	createSnapshot(t, path, f, stamp)
	p := new(publisher)
	p.current.Store(publish(t, path, stamp, 1))
	server := httptest.NewServer(p)
	t.Cleanup(server.Close)
	manifest := server.URL + "/snapshot-manifest.json"
	// Preserve the original Python schema, including the epoch-valued fields,
	// so a replacement worker must resume existing installations unchanged.
	queue := database(t, "sqlite3", filepath.Join(root, "queue.sqlite")+"?_busy_timeout=30000")
	execute(t, queue, `CREATE TABLE deliveries (
        id TEXT PRIMARY KEY, manifest_url TEXT NOT NULL, snapshot_sha256 TEXT NOT NULL,
        generated_at TEXT NOT NULL, status TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
        next_attempt_at REAL NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
        report_json TEXT NOT NULL DEFAULT '', created_at REAL NOT NULL, updated_at REAL NOT NULL
      )`)
	const first = "pipeline-delivery-123456789"
	p.enqueue(t, queue, first, manifest)
	interruptTransaction(t, owner, binary, root, server.URL)
	if scalar[int](t, owner, `SELECT count(*) FROM "Course"`) != 0 {
		t.Fatal("interrupted transaction leaked courses")
	}

	w := startWorker(t, binary, root, server.URL)
	w.until(t, "post-commit purge failure", func() bool {
		return scalar[bool](t, queue, `SELECT status='pending' AND attempts=2 AND last_error='cache_acknowledgment_failed' FROM deliveries WHERE id=?`, first)
	})
	current := p.current.Load()
	if !scalar[bool](t, queue, `SELECT json_extract(report_json,'$.outcome')='committed'
        AND json_extract(report_json,'$.snapshot.sha256')=? AND json_extract(report_json,'$.snapshot.generatedAt')=?
        FROM deliveries WHERE id=?`, current.sha, current.generated, first) {
		t.Fatal("queue did not retain the committed generation's report")
	}
	if scalar[string](t, owner, `SELECT "snapshotSha256" FROM "StaticImportState" WHERE id='global'`) != current.sha {
		t.Fatal("failed purge lost the committed generation")
	}
	downloads := p.downloads.Load()
	p.accept.Store(true)
	execute(t, queue, `UPDATE deliveries SET next_attempt_at=0 WHERE id=?`, first)
	w.completed(t, queue, first, 3, p.current.Load(), "unchanged")
	if p.downloads.Load() != downloads || p.purges.Load() != 1 {
		t.Fatal("receipt recovery must purge exactly once without downloading again")
	}
	f.checkImported(t, owner)
	original := scheduleLinks(t, owner)
	if len(original) != len(f.Schedules) {
		t.Fatal("missing schedule or participation")
	}
	for i, link := range original {
		if float64(link.Participation) != f.Schedules[i]["periods"] {
			t.Fatalf("schedule %d missing teacher periods", i)
		}
	}
	dirtySchedules(t, owner, original[0].ID)
	for _, day := range []int{2, 3, 4} {
		current := publish(t, path, stamp, day)
		p.current.Store(current)
		id := fmt.Sprintf("pipeline-generation-%d", day)
		p.enqueue(t, queue, id, manifest)
		w.completed(t, queue, id, 1, current, "committed")
		if !slices.Equal(scheduleLinks(t, owner), original) {
			t.Fatal("changed semester did not repair schedules and links in place")
		}
		w.checkMemory(t, day, current.size)
	}
	if p.purges.Load() != 4 {
		t.Fatalf("unexpected purge count %d", p.purges.Load())
	}
	f.checkImported(t, owner)
	const firstID = "1296303965593841666"
	f.checkObservations(t, owner, stamp, stamp, firstID)

	// Revision 10 did not write every source observation. Replay fills absent
	// rows and preserves evidence newer than the archived publication.
	newer := stamp.Add(time.Second)
	execute(t, owner, `DELETE FROM "YoungEventObservation" WHERE source <> 'active'`)
	execute(t, owner, `UPDATE "YoungEventObservation" SET "observedAt"=$1 WHERE source='active'`, newer)
	execute(t, owner, `UPDATE "StaticImportState" SET "transformRevision"=10 WHERE id='global'`)
	const replay = "pipeline-observation-backfill"
	p.enqueue(t, queue, replay, manifest)
	w.completed(t, queue, replay, 1, p.current.Load(), "committed")
	f.checkImported(t, owner)
	f.checkObservations(t, owner, stamp, newer, firstID)

	revised := stamp.Add(2 * time.Second)
	source := database(t, "sqlite3", path)
	execute(t, source, `UPDATE metadata SET value=? WHERE key='young_events_synced_at'`, revised.Format(time.RFC3339Nano))
	execute(t, source, `UPDATE upstream_fetches SET fetched_at=? WHERE id=5`, revised.Format(time.RFC3339Nano))
	execute(t, source, `UPDATE young_event_payloads SET payload_json=json_set(payload_json,'$.bigIdentifier',1296303965593841668)
        WHERE young_id='fixture-young' AND fetch_id=5`)
	must(t, source.Close())
	p.current.Store(publish(t, path, stamp, 5))
	const update = "pipeline-observation-upstream-revision"
	p.enqueue(t, queue, update, manifest)
	w.completed(t, queue, update, 1, p.current.Load(), "committed")
	f.checkObservations(t, owner, stamp, revised, "1296303965593841668")
}

func interruptTransaction(t *testing.T, owner *sql.DB, binary, root, origin string) {
	t.Helper()
	blocker, err := owner.BeginTx(t.Context(), nil)
	must(t, err)
	defer blocker.Rollback()
	_, err = blocker.ExecContext(t.Context(), `LOCK TABLE "Section" IN ACCESS EXCLUSIVE MODE`)
	must(t, err)
	w := startWorker(t, binary, root, origin)
	w.until(t, "locked transaction", func() bool {
		return scalar[bool](t, owner, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname=current_database()
            AND usename='life_ustc_importer' AND wait_event_type='Lock')`)
	})
	_, err = owner.ExecContext(t.Context(), `INSERT INTO "StaticImportLease" (id) VALUES (1) ON CONFLICT DO NOTHING`)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "55P03" {
		t.Fatalf("competing lease was not rejected: %v", err)
	}
	must(t, w.process.Kill())
	<-w.done
}

type scheduleLink struct{ ID, Periods, Teacher, Participation int }

func scheduleLinks(t *testing.T, db *sql.DB) []scheduleLink {
	t.Helper()
	r, err := db.QueryContext(t.Context(), `
        SELECT s.id, s.periods, p."B" AS teacher, p.periods AS participation
        FROM "Schedule" s LEFT JOIN "_ScheduleTeachers" p ON p."A"=s.id
        ORDER BY s.date`)
	must(t, err)
	defer r.Close()
	var list []scheduleLink
	for r.Next() {
		var link scheduleLink
		must(t, r.Scan(&link.ID, &link.Periods, &link.Teacher, &link.Participation))
		list = append(list, link)
	}
	must(t, r.Err())
	return list
}

func dirtySchedules(t *testing.T, db *sql.DB, id int) {
	t.Helper()
	execute(t, db, `UPDATE "Schedule" SET periods=99 WHERE id=$1`, id)
	execute(t, db, `UPDATE "_ScheduleTeachers" SET periods=99 WHERE "A"=$1`, id)
	// Exercise a later batch where every section should be unscheduled.
	n, err := execute(t, db, `
      WITH extra AS (
        INSERT INTO "ScheduleGroup" ("jwId", no, "limitCount", "stdCount", "actualPeriods", "isDefault", "sectionId")
        SELECT 99999, 1, 30, 20, 32, true, id FROM "Section" WHERE "jwId"=8999
        RETURNING id, "sectionId"
      )
      INSERT INTO "Schedule" (periods, weekday, "startTime", "endTime", "weekIndex",
                              "startUnit", "endUnit", "sectionId", "scheduleGroupId")
      SELECT 2, 1, 750, 925, 1, 1, 2, "sectionId", id FROM extra`).RowsAffected()
	must(t, err)
	if n != 1 {
		t.Fatal("could not seed stale slot")
	}
}
