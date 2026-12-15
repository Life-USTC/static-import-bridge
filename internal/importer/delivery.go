package importer

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

type Delivery struct {
	Reuse               *AcademicCache
	ManifestURL         string
	CacheDir            string
	CacheLimitBytes     *int64
	ExpectedSHA256      string
	ExpectedGeneratedAt string
	DryRun              bool
	Purge               CachePurge
}

type CachePurge struct {
	Origin    string
	Secret    string `json:"-"`
	AllowSkip bool
}

// ErrDeliveryManifestMismatch means the published manifest failed the queued identity check.
var ErrDeliveryManifestMismatch = errors.New("published manifest differs from queued delivery")

// ImportFile is the single-run entry point for an existing local snapshot.
// It does not prune the worker cache or bypass generation and purge checks.
func ImportFile(ctx context.Context, db *gorm.DB, client *http.Client, path string, dryRun bool, purge CachePurge) (Report, error) {
	identity, err := snapshot.FileIdentity(ctx, path)
	if err != nil {
		return Report{}, err
	}
	report, err := RunImport(ctx, db, ImportConfig{Path: path, SHA256: identity.SHA256, DryRun: dryRun})
	if err != nil {
		return Report{}, err
	}
	return report, purge.complete(ctx, db, client, report)
}

// Process imports one publication. Queue ownership, retry scheduling and
// acknowledgment remain with the caller. A post-commit purge error returns
// the committed report together with an error so the caller can retry.
func (d Delivery) Process(ctx context.Context, db *gorm.DB, client *http.Client) (Report, error) {
	m, err := snapshot.ReadManifest(ctx, client, d.ManifestURL)
	if err != nil {
		return Report{}, err
	}
	now := time.Now()
	stamp, err := ParseSnapshotTime(m.GeneratedAt, now)
	if err != nil {
		return Report{}, err
	}
	if d.ExpectedSHA256 != "" || d.ExpectedGeneratedAt != "" {
		expected, err := ParseSnapshotTime(d.ExpectedGeneratedAt, now)
		if err != nil || !expected.Equal(stamp) || submillis(d.ExpectedGeneratedAt) != submillis(m.GeneratedAt) || d.ExpectedSHA256 != m.Snapshot.SHA256 {
			return Report{}, ErrDeliveryManifestMismatch
		}
	}
	generation := Generation{stamp, m.Snapshot.SHA256, TransformRevision}
	if !d.DryRun {
		var done bool
		err = Transaction(ctx, db, func(tx *gorm.DB) error { var err error; done, err = Check(tx, generation); return err })
		if err != nil {
			return Report{}, err
		}
		if done {
			report := Report{Mode: "apply", Outcome: "unchanged", Snapshot: ImportSnapshot{m.Snapshot.SHA256, m.Schema, m.GeneratedAt}, SourceAvailability: m.Availability, Reconciliation: Reconciliation{SectionPresence: map[string]string{"status": "already-applied"}}}
			return report, d.Purge.complete(ctx, db, client, report)
		}
	}
	path, err := snapshot.Materialize(ctx, client, d.ManifestURL, d.CacheDir, m, d.CacheLimitBytes)
	if err != nil {
		return Report{}, err
	}
	report, err := RunImport(ctx, db, ImportConfig{Reuse: d.Reuse, Path: path, SHA256: m.Snapshot.SHA256, ManifestGeneratedAt: m.GeneratedAt, DryRun: d.DryRun})
	if err != nil {
		return Report{}, err
	}
	return report, d.Purge.complete(ctx, db, client, report)
}

const catalogTag = "catalog"

func purgeEndpoint(origin string) (*url.URL, string, error) {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, "", errors.New("invalid cache purge origin")
	}
	host := strings.ToLower(u.Host)
	if u.Scheme == "http" && u.Port() == "80" || u.Scheme == "https" && u.Port() == "443" {
		host = strings.TrimSuffix(host, ":"+u.Port())
	}
	target := &url.URL{Scheme: u.Scheme, Host: host}
	key, err := encodeProfileJSON([2]string{target.String(), catalogTag})
	if err != nil {
		return nil, "", err
	}
	target.Path = "/_internal/edge-cache/purge"
	return target, fmt.Sprintf("purge:catalog:%x", sha256.Sum256([]byte(key))), nil
}

func (p CachePurge) complete(ctx context.Context, db *gorm.DB, client *http.Client, report Report) error {
	if report.Outcome == "rolled-back" {
		return nil
	}
	secret := strings.TrimSpace(p.Secret)
	if strings.TrimSpace(p.Origin) == "" || secret == "" {
		if p.AllowSkip {
			return nil
		}
		return errors.New("catalog cache purge is not configured")
	}
	target, id, err := purgeEndpoint(p.Origin)
	if err != nil {
		return err
	}
	var current State
	db = db.WithContext(ctx)
	err = db.First(&current, "id = ?", "global").Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	matches := current.SHA256 == report.Snapshot.SHA256 && current.Revision == TransformRevision
	if matches && report.Outcome == "unchanged" {
		var last State
		err = db.First(&last, "id = ?", id).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if last.SHA256 == current.SHA256 && last.Revision == current.Revision && last.GeneratedAt.Equal(current.UpdatedAt) {
			return nil
		}
	}
	if err = requestPurge(ctx, client, target, secret); err != nil {
		return err
	}
	// Never acknowledge a later generation that committed during this request.
	if !matches {
		return nil
	}
	return Record(db, id, Generation{current.UpdatedAt, current.SHA256, current.Revision}, nil)
}

func requestPurge(ctx context.Context, client *http.Client, target *url.URL, secret string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), nil)
	if err != nil {
		return errors.New("invalid catalog purge request")
	}
	request.Header.Set("X-Edge-Cache-Purge-Secret", secret)
	// A cross-origin redirect must never receive this machine credential.
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := direct.Do(request)
	if err != nil {
		return errors.New("catalog purge request failed")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("catalog purge returned HTTP %d", response.StatusCode)
	}
	var receipt struct {
		Purged []string `json:"purged"`
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 65537))
	if err != nil || len(body) > 65536 || json.Unmarshal(body, &receipt) != nil || !slices.Contains(receipt.Purged, catalogTag) {
		return errors.New("catalog cache purge was not acknowledged")
	}
	return nil
}
