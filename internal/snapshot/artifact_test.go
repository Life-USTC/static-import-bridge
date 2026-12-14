package snapshot

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func identity(data []byte) Artifact {
	sum := sha256.Sum256(data)
	return Artifact{hex.EncodeToString(sum[:]), int64(len(data))}
}
func fixture(t *testing.T) (Manifest, []byte, []byte) {
	t.Helper()
	raw := bytes.Repeat([]byte("SQLite fixture payload\n"), 1024)
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	_, _ = writer.Write(raw)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	compressed := buffer.Bytes()
	return Manifest{Version: 1, Schema: "6", GeneratedAt: "2026-12-02T00:00:00Z", Health: "complete", Availability: Availability{[]int64{}, []int64{}}, Snapshot: identity(raw), Compressed: CompressedArtifact{identity(compressed), "snapshot.sqlite.gz"}}, raw, compressed
}
func TestVerifiedCacheAndCorruptionRecovery(t *testing.T) {
	m, raw, compressed := fixture(t)
	downloads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/snapshot-manifest.json" {
			_ = json.NewEncoder(w).Encode(m)
			return
		}
		downloads++
		_, _ = w.Write(compressed)
	}))
	defer server.Close()
	target := server.URL + "/snapshot-manifest.json"
	cache := t.TempDir()
	manifest, err := ReadManifest(t.Context(), server.Client(), target)
	if err != nil {
		t.Fatal(err)
	}
	path, err := Materialize(t.Context(), server.Client(), target, cache, manifest, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, raw) {
		t.Fatal("snapshot differs")
	}
	if err = os.WriteFile(path, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Materialize(t.Context(), server.Client(), target, cache, m, nil); err != nil {
		t.Fatal(err)
	}
	if downloads != 1 {
		t.Fatalf("compressed cache not reused: %d", downloads)
	}
	server.Close()
	if _, err = Materialize(t.Context(), server.Client(), target, cache, m, nil); err != nil {
		t.Fatalf("valid cache requested network: %v", err)
	}
}

func TestBudgetedMaterialization(t *testing.T) {
	for _, mode := range []string{"raw fits", "both fit", "raw exceeds budget", "verified retry", "corrupt retry"} {
		t.Run(mode, func(t *testing.T) {
			m, raw, packed := fixture(t)
			budget := m.Snapshot.Size + m.Compressed.Size - 1
			cache := t.TempDir()
			compressed := filepath.Join(cache, m.Compressed.SHA256+".sqlite.gz")
			switch mode {
			case "both fit":
				budget++
			case "raw exceeds budget":
				budget = m.Snapshot.Size - 1
			case "verified retry", "corrupt retry":
				seed := packed
				if mode == "corrupt retry" {
					seed = []byte("corrupt")
				}
				if err := os.WriteFile(compressed, seed, 0600); err != nil {
					t.Fatal(err)
				}
			}
			downloads := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				downloads++
				_, _ = w.Write(packed)
			}))
			defer server.Close()
			target := server.URL + "/manifest"
			path, err := Materialize(t.Context(), server.Client(), target, cache, m, &budget)
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, raw) {
				t.Fatalf("snapshot differs: %v", err)
			}
			got, err = os.ReadFile(compressed)
			if mode == "raw fits" {
				if !os.IsNotExist(err) {
					t.Fatalf("raw-only path kept a compressed copy: %v", err)
				}
			} else if err != nil || !bytes.Equal(got, packed) {
				t.Fatalf("compressed retry copy differs: %v", err)
			}
			server.Close()
			wantDownloads := 1
			if mode == "verified retry" {
				wantDownloads = 0
			}
			if downloads != wantDownloads {
				t.Fatalf("downloads = %d, want %d", downloads, wantDownloads)
			}
			if _, err = Materialize(t.Context(), server.Client(), target, cache, m, &budget); err != nil {
				t.Fatalf("verified raw cache failed offline: %v", err)
			}
		})
	}
}

func TestInvalidArtifactsNeverPublish(t *testing.T) {
	for _, mode := range []string{"download digest", "download too long", "download too short", "expanded size", "expanded digest", "truncated gzip", "trailing gzip data", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			m, _, compressed := fixture(t)
			switch mode {
			case "download digest":
				m.Compressed.SHA256 = strings.Repeat("0", 64)
			case "download too long":
				m.Compressed.Size--
			case "download too short":
				m.Compressed.Size++
			case "expanded size":
				m.Snapshot.Size = 1
			case "expanded digest":
				m.Snapshot.SHA256 = strings.Repeat("0", 64)
			case "truncated gzip":
				compressed = compressed[:len(compressed)-5]
				m.Compressed.Artifact = identity(compressed)
			case "trailing gzip data":
				compressed = append(compressed, []byte("trailing data")...)
				m.Compressed.Artifact = identity(compressed)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(compressed) }))
			defer server.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "cancelled" {
				cancel()
			}
			budget := m.Snapshot.Size
			for _, limit := range []*int64{nil, &budget} {
				cache := t.TempDir()
				_, err := Materialize(ctx, server.Client(), server.URL+"/snapshot-manifest.json", cache, m, limit)
				if err == nil {
					t.Fatal("invalid artifact accepted")
				}
				if _, err = os.Stat(filepath.Join(cache, m.Snapshot.SHA256+".sqlite")); !os.IsNotExist(err) {
					t.Fatal("invalid raw cache published")
				}
				entries, _ := os.ReadDir(cache)
				for _, entry := range entries {
					if limit != nil || strings.HasPrefix(entry.Name(), ".snapshot-") {
						t.Fatal("invalid download left unexpected cache files")
					}
				}
			}
		})
	}
}

func TestInterruptedRawDownloadRetries(t *testing.T) {
	m, _, packed := fixture(t)
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if downloads.Add(1) == 1 {
			_, _ = w.Write(packed[:len(packed)/2])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = w.Write(packed)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	budget, cache, target := m.Snapshot.Size, t.TempDir(), server.URL+"/manifest"
	interrupted := make(chan error, 1)
	go func() {
		_, err := Materialize(ctx, server.Client(), target, cache, m, &budget)
		interrupted <- err
	}()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	probe := time.NewTicker(time.Millisecond)
	defer probe.Stop()
waiting:
	for {
		select {
		case err := <-interrupted:
			t.Fatalf("download finished before interruption: %v", err)
		case <-deadline.C:
			t.Fatal("raw staging did not start")
		case <-probe.C:
			staged, err := filepath.Glob(filepath.Join(cache, ".snapshot-*"))
			if err == nil && len(staged) > 0 {
				break waiting
			}
		}
	}
	cancel()
	select {
	case err := <-interrupted:
		if err == nil {
			t.Fatal("interrupted download succeeded")
		}
	case <-deadline.C:
		t.Fatal("interrupted download did not stop")
	}
	if entries, err := os.ReadDir(cache); err != nil || len(entries) != 0 {
		t.Fatalf("interrupted download left unexpected files: %v %v", entries, err)
	}
	if _, err := Materialize(t.Context(), server.Client(), target, cache, m, &budget); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	if downloads.Load() != 2 {
		t.Fatalf("downloads = %d, want 2", downloads.Load())
	}
}

func TestManifestContract(t *testing.T) {
	m, _, _ := fixture(t)
	valid, _ := json.Marshal(m)
	for _, value := range []string{string(valid) + ` {}`, strings.Replace(string(valid), `"manifestVersion":1`, `"manifestVersion":2`, 1), strings.Replace(string(valid), `"health":"complete"`, `"health":"other"`, 1), strings.Repeat(" ", 65537)} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(value)) }))
		if _, err := ReadManifest(t.Context(), server.Client(), server.URL); err == nil {
			t.Error("invalid manifest accepted")
		}
		server.Close()
	}
}
