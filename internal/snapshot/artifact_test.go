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
	"testing"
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
	path, err := Materialize(t.Context(), server.Client(), target, cache, manifest)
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
	if _, err = Materialize(t.Context(), server.Client(), target, cache, m); err != nil {
		t.Fatal(err)
	}
	if downloads != 1 {
		t.Fatalf("compressed cache not reused: %d", downloads)
	}
	server.Close()
	if _, err = Materialize(t.Context(), server.Client(), target, cache, m); err != nil {
		t.Fatalf("valid cache requested network: %v", err)
	}
}
func TestInvalidArtifactsNeverPublish(t *testing.T) {
	for _, mode := range []string{"download digest", "expanded size", "expanded digest", "truncated gzip", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			m, _, compressed := fixture(t)
			switch mode {
			case "download digest":
				m.Compressed.SHA256 = strings.Repeat("0", 64)
			case "expanded size":
				m.Snapshot.Size = 1
			case "expanded digest":
				m.Snapshot.SHA256 = strings.Repeat("0", 64)
			case "truncated gzip":
				compressed = compressed[:len(compressed)-5]
				m.Compressed.Artifact = identity(compressed)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(compressed) }))
			defer server.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "cancelled" {
				cancel()
			}
			cache := t.TempDir()
			_, err := Materialize(ctx, server.Client(), server.URL+"/snapshot-manifest.json", cache, m)
			if err == nil {
				t.Fatal("invalid artifact accepted")
			}
			if _, err = os.Stat(filepath.Join(cache, m.Snapshot.SHA256+".sqlite")); !os.IsNotExist(err) {
				t.Fatal("invalid raw cache published")
			}
			entries, _ := os.ReadDir(cache)
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".snapshot-") {
					t.Fatal("temporary download leaked")
				}
			}
		})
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
