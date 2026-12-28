// Package snapshot implements the published snapshot transport contract.
package snapshot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/klauspost/compress/gzip"
)

type Artifact struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}
type CompressedArtifact struct {
	Artifact
	URL string `json:"url"`
}
type Availability struct {
	Curriculum []int64 `json:"unavailableCurriculumSemesterJwIds"`
	Exams      []int64 `json:"unavailableExamSemesterJwIds"`
}
type BuilderStatus struct {
	Status           string `json:"status"`
	LastSuccessfulAt string `json:"lastSuccessfulAt"`
	Error            string `json:"error,omitempty"`
}
type Manifest struct {
	Version      int                      `json:"manifestVersion"`
	Schema       string                   `json:"snapshotSchemaVersion"`
	GeneratedAt  string                   `json:"generatedAt"`
	Health       string                   `json:"health"`
	Availability Availability             `json:"sourceAvailability"`
	Retained     []int64                  `json:"retainedCurriculumSemesterJwIds"`
	Builders     map[string]BuilderStatus `json:"builders"`
	Snapshot     Artifact                 `json:"snapshot"`
	Compressed   CompressedArtifact       `json:"compressedSnapshot"`
}

var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (m Manifest) Validate() error {
	if m.Version != 1 || m.Schema != "6" {
		return errors.New("unsupported snapshot contract")
	}
	if _, err := time.Parse(time.RFC3339Nano, m.GeneratedAt); err != nil {
		return errors.New("invalid snapshot timestamp")
	}
	if m.Health != "complete" && m.Health != "degraded" {
		return errors.New("invalid snapshot health")
	}
	for _, a := range []Artifact{m.Snapshot, m.Compressed.Artifact} {
		if !digestPattern.MatchString(a.SHA256) || a.Size < 0 || a.Size == math.MaxInt64 {
			return errors.New("invalid artifact identity")
		}
	}
	if m.Compressed.URL == "" || m.Availability.Curriculum == nil || m.Availability.Exams == nil {
		return errors.New("incomplete manifest")
	}
	for _, ids := range [][]int64{m.Availability.Curriculum, m.Availability.Exams} {
		for _, id := range ids {
			if id <= 0 {
				return errors.New("invalid unavailable semester")
			}
		}
	}
	return nil
}
func endpoint(value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("artifact URL must be credential-free HTTP(S)")
	}
	return u, nil
}
func fetch(ctx context.Context, client *http.Client, target string) (io.ReadCloser, error) {
	if _, err := endpoint(target); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, errors.New("snapshot request failed")
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("snapshot HTTP %d", response.StatusCode)
	}
	return response.Body, nil
}
func ReadManifest(ctx context.Context, client *http.Client, target string) (Manifest, error) {
	body, err := fetch(ctx, client, target)
	if err != nil {
		return Manifest{}, err
	}
	defer body.Close()
	return DecodeManifest(body)
}

// DecodeManifest validates a manifest from either a publication or a saved
// local copy using the same format and bounds.
func DecodeManifest(body io.Reader) (Manifest, error) {
	var m Manifest
	data, err := io.ReadAll(io.LimitReader(body, 65537))
	if err != nil {
		return m, err
	}
	if len(data) > 65536 {
		return m, errors.New("manifest too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&m); err != nil {
		return m, err
	}
	if err = decoder.Decode(new(any)); err != io.EOF {
		return m, errors.New("trailing manifest data")
	}
	return m, m.Validate()
}

// contextReader also makes cached-file hashing and decompression cancellable.
type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// FileIdentity hashes a local SQLite input with the same cancellation and
// identity rules as a previously downloaded artifact.
func FileIdentity(ctx context.Context, path string) (Artifact, error) {
	file, err := os.Open(path)
	if err != nil {
		return Artifact{}, err
	}
	defer file.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, contextReader{ctx, file})
	if err != nil {
		return Artifact{}, err
	}
	return Artifact{SHA256: hex.EncodeToString(hash.Sum(nil)), Size: n}, nil
}

func valid(ctx context.Context, path string, a Artifact) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != a.Size {
		return false
	}
	identity, err := FileIdentity(ctx, path)
	return err == nil && identity == a
}
func publish(ctx context.Context, dir, path string, reader io.Reader, a Artifact) error {
	file, err := os.CreateTemp(dir, ".snapshot-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	hash := sha256.New()
	// Bound both downloads and gzip expansion to the declared artifact size.
	limited := io.LimitReader(contextReader{ctx, reader}, a.Size+1)
	n, err := io.CopyBuffer(io.MultiWriter(artifactWriter(file), hash), limited, make([]byte, 256<<10))
	if err != nil {
		return err
	}
	if n != a.Size || hex.EncodeToString(hash.Sum(nil)) != a.SHA256 {
		return errors.New("artifact size or SHA-256 mismatch")
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// verifiedGzip checks the complete compressed identity when gzip reaches EOF.
// publish waits for that EOF as well as the raw identity before renaming.
type verifiedGzip struct {
	io.Reader
	source   *io.LimitedReader
	digest   hash.Hash
	artifact Artifact
}

func (r verifiedGzip) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF && (r.source.N != 1 || hex.EncodeToString(r.digest.Sum(nil)) != r.artifact.SHA256) {
		return n, errors.New("compressed artifact size or SHA-256 mismatch")
	}
	return n, err
}

func publishExpanded(ctx context.Context, cache, raw string, body io.Reader, m Manifest) error {
	source := &io.LimitedReader{R: contextReader{ctx, body}, N: m.Compressed.Size + 1}
	digest := sha256.New()
	stream := bufio.NewReaderSize(io.TeeReader(source, digest), 128<<10)
	reader, err := gzip.NewReader(stream)
	if err != nil {
		return err
	}
	defer reader.Close()
	return publish(ctx, cache, raw, verifiedGzip{reader, source, digest, m.Compressed.Artifact}, m.Snapshot)
}

func Materialize(ctx context.Context, client *http.Client, manifestURL, cache string, m Manifest, cacheLimit *int64) (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	base, err := endpoint(manifestURL)
	if err != nil {
		return "", err
	}
	relative, err := url.Parse(m.Compressed.URL)
	if err != nil {
		return "", err
	}
	target := base.ResolveReference(relative).String()
	if _, err = endpoint(target); err != nil {
		return "", err
	}
	if cacheLimit != nil {
		err = Reserve(ctx, cache, m, *cacheLimit)
	} else {
		err = os.MkdirAll(cache, 0750)
	}
	if err != nil {
		return "", err
	}
	raw := filepath.Join(cache, m.Snapshot.SHA256+".sqlite")
	if valid(ctx, raw, m.Snapshot) {
		return raw, nil
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	compressed := filepath.Join(cache, m.Compressed.SHA256+".sqlite.gz")
	if !valid(ctx, compressed, m.Compressed.Artifact) {
		body, err := fetch(ctx, client, target)
		if err != nil {
			return "", err
		}
		// Avoid exceeding the worker budget for a cold fetch when the raw
		// file fits on its own. Keep the normal recovery path for a gzip
		// already present, including replacing a corrupt retry copy.
		if cacheLimit != nil && m.Snapshot.Size <= *cacheLimit && m.Compressed.Size > *cacheLimit-m.Snapshot.Size {
			if _, err = os.Lstat(compressed); errors.Is(err, os.ErrNotExist) {
				err = publishExpanded(ctx, cache, raw, body, m)
				body.Close()
				if err != nil {
					return "", err
				}
				return raw, nil
			}
		}
		err = publish(ctx, cache, compressed, body, m.Compressed.Artifact)
		body.Close()
		if err != nil {
			return "", err
		}
	}
	file, err := os.Open(compressed)
	if err != nil {
		return "", err
	}
	defer file.Close()
	// The compressed snapshot is hundreds of megabytes even for metadata
	// changes. A buffered byte reader avoids repeated small file reads.
	reader, err := gzip.NewReader(bufio.NewReaderSize(file, 128<<10))
	if err != nil {
		return "", err
	}
	defer reader.Close()
	if err = publish(ctx, cache, raw, reader, m.Snapshot); err != nil {
		return "", err
	}
	return raw, nil
}
