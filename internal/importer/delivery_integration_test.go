package importer

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

// Isolate the fixtures from the rest of the schema contract tests. The
// importer creates no schema objects or owner connections.
func restrictedFixture(t *testing.T) *gorm.DB {
	t.Helper()
	url := os.Getenv("BRIDGE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("disposable PostgreSQL not configured")
	}
	db, err := Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	t.Cleanup(func() { tx.Rollback() })
	return tx
}

type testPublication struct {
	manifest snapshot.Manifest
	archive  []byte
}

func makePublication(t *testing.T, stamp string, mutation string) testPublication {
	t.Helper()
	path := academicFixture(t, fmt.Sprintf("UPDATE metadata SET value='%s' WHERE key='generated_at';", stamp)+mutation)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zipped := gzip.NewWriter(&buf)
	if _, err = zipped.Write(body); err != nil {
		t.Fatal(err)
	}
	if err = zipped.Close(); err != nil {
		t.Fatal(err)
	}
	artifact := func(b []byte) snapshot.Artifact {
		hash := sha256.Sum256(b)
		return snapshot.Artifact{SHA256: hex.EncodeToString(hash[:]), Size: int64(len(b))}
	}
	return testPublication{snapshot.Manifest{
		Version: 1, Schema: "6", GeneratedAt: stamp, Health: "complete",
		Availability: snapshot.Availability{Curriculum: []int64{}, Exams: []int64{}},
		Snapshot:     artifact(body), Compressed: snapshot.CompressedArtifact{Artifact: artifact(buf.Bytes()), URL: "source.gz"},
	}, buf.Bytes()}
}

func TestPostgresDeliveryRecovery(t *testing.T) {
	tx := restrictedFixture(t)
	// A different contract test may already have a global state row.
	baseline := Generation{time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), strings.Repeat("0", 64), 9}
	if err := Record(tx, "global", baseline, nil); err != nil {
		t.Fatal(err)
	}
	current := makePublication(t, "2026-01-01T00:00:00.123456Z", "")
	next := makePublication(t, "2026-01-01T00:00:01Z", `UPDATE jw_ws_schedule_table_datum_result_lessonList SET stdCount=29;`)
	var publication atomic.Pointer[testPublication]
	publication.Store(&current)
	var downloads, purges atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest":
			json.NewEncoder(w).Encode(publication.Load().manifest)
		case "/source.gz":
			downloads.Add(1)
			w.Write(publication.Load().archive)
		case "/_internal/edge-cache/purge":
			if r.Method != http.MethodPost || r.Header.Get("X-Edge-Cache-Purge-Secret") != "fixture" {
				w.WriteHeader(403)
				return
			}
			if purges.Add(1) == 1 {
				w.Write([]byte(`{"purged":[]}`))
				return
			}
			w.Write([]byte(`{"purged":["catalog"]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer endpoint.Close()
	d := Delivery{ManifestURL: endpoint.URL + "/manifest", CacheDir: t.TempDir(), ExpectedSHA256: current.manifest.Snapshot.SHA256, ExpectedGeneratedAt: "2026-01-01T00:00:00.123455Z", Purge: CachePurge{Origin: endpoint.URL, Secret: "fixture"}}
	run := func() (Report, error) { return d.Process(t.Context(), tx, endpoint.Client()) }
	if _, err := run(); err == nil || downloads.Load() != 0 {
		t.Fatal("queued generation mismatch was not rejected before download")
	}
	d.ExpectedGeneratedAt = current.manifest.GeneratedAt
	report, err := run()
	if err == nil || report.Outcome != "committed" || purges.Load() != 1 {
		t.Fatalf("expected a committed but unacknowledged import: %s, %v", report.Outcome, err)
	}
	if report.PlannedRecordCounts["schedules"] != 1 || report.DatabaseRecordCounts["sections"] < 1 {
		t.Fatal("missing committed counts")
	}
	for range 2 {
		report, err = run()
		if err != nil || report.Outcome != "unchanged" || report.PlannedRecordCounts != nil {
			t.Fatalf("replay: %+v, %v", report, err)
		}
	}
	if downloads.Load() != 1 || purges.Load() != 2 {
		t.Fatal("replay downloaded the snapshot again or repeated an acknowledged purge")
	}
	read := func() Section {
		var section Section
		if err := tx.Where(`"jwId"=?`, 101).Take(&section).Error; err != nil {
			t.Fatal(err)
		}
		return section
	}
	old := read()
	publication.Store(&next)
	d.ExpectedGeneratedAt = ""
	d.ExpectedSHA256 = ""
	d.DryRun = true
	report, err = run()
	if err != nil || report.Outcome != "rolled-back" || report.DatabaseRecordCounts != nil || purges.Load() != 2 {
		t.Fatalf("dry run: %+v, %v", report, err)
	}
	if row := read(); *row.StdCount != 20 || row.ID != old.ID {
		t.Fatal("dry run replaced the stored section")
	}
	d.DryRun = false
	report, err = run()
	if err != nil || report.Outcome != "committed" || purges.Load() != 3 || downloads.Load() != 2 {
		t.Fatalf("next generation: %+v, %v", report, err)
	}
	if row := read(); *row.StdCount != 29 || row.ID != old.ID {
		t.Fatal("single edit lost section identity")
	}
	publication.Store(&current)
	if _, err = run(); !errors.Is(err, ErrStale) || purges.Load() != 3 || downloads.Load() != 2 {
		t.Errorf("stale delivery: %v", err)
	}
}

func TestPurgeRejectsRedirects(t *testing.T) {
	var forwarded atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			forwarded.Store(true)
		}
		http.Redirect(w, r, "/next", http.StatusFound)
	}))
	defer server.Close()
	target, _, err := purgeEndpoint(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	err = requestPurge(t.Context(), server.Client(), target, "sensitive-fixture")
	if err == nil || strings.Contains(err.Error(), "sensitive-fixture") || forwarded.Load() {
		t.Fatal("purge followed a redirect or leaked a credential")
	}
}

func TestPurgeRequiresConfiguredOriginAndSecret(t *testing.T) {
	report := Report{Outcome: "committed"}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	for _, config := range []CachePurge{
		{Origin: server.URL},
		{Secret: "private-fixture"},
		{Origin: " ", Secret: "private-fixture"},
		{Origin: server.URL, Secret: "\n\t"},
	} {
		if err := config.complete(t.Context(), nil, server.Client(), report); err == nil || strings.Contains(err.Error(), "private-fixture") {
			t.Fatal("missing cache settings accepted or disclosed")
		}
		config.AllowSkip = true
		if err := config.complete(t.Context(), nil, server.Client(), report); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("incomplete configuration sent a purge request")
	}
}
