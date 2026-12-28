package bridge

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var deliveryID = regexp.MustCompile(`^[A-Za-z0-9-]{16,80}$`)
var snapshotSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)
var timestampDigits = regexp.MustCompile(`^[0-9]+$`)
var releaseManifestPath = regexp.MustCompile(`^/Life-USTC/static/releases/(?:latest/download|download/[^/]+)/manifest\.json$`)

const maxBody = 16384

func Signature(secret, timestamp, id string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "." + id + "."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func jsonResponse(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func Webhook(queue *Queue, secret, host string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fail := func(status int, reason string) { jsonResponse(w, status, map[string]string{"error": reason}) }
		if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
			counts, err := queue.Counts(r.Context())
			if err != nil {
				fail(503, "queue_unavailable")
				return
			}
			jsonResponse(w, 200, map[string]any{"status": "ok", "deliveries": counts})
			return
		}
		if r.URL.Path != "/api/static-import" || r.Method != http.MethodPost {
			fail(404, "not_found")
			return
		}
		timestamp := r.Header.Get("X-Static-Import-Timestamp")
		id := r.Header.Get("X-Static-Import-Delivery")
		seconds, err := strconv.ParseInt(timestamp, 10, 64)
		now := time.Now().Unix()
		if err != nil || !timestampDigits.MatchString(timestamp) || !deliveryID.MatchString(id) || seconds < now-300 || seconds > now+300 {
			fail(400, "invalid_delivery")
			return
		}
		if r.ContentLength <= 0 || r.ContentLength > maxBody {
			fail(413, "invalid_content_length")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil || int64(len(body)) != r.ContentLength {
			fail(400, "invalid_delivery")
			return
		}
		if !hmac.Equal([]byte(r.Header.Get("X-Static-Import-Signature")), []byte(Signature(secret, timestamp, id, body))) {
			fail(401, "invalid_signature")
			return
		}
		delivery, valid := notification(id, host, body)
		if !valid {
			fail(400, "invalid_delivery")
			return
		}
		status, err := queue.Enqueue(r.Context(), delivery)
		if err != nil {
			fail(503, "queue_unavailable")
			return
		}
		if status == "conflict" {
			fail(http.StatusConflict, "delivery_conflict")
			return
		}
		jsonResponse(w, 202, map[string]string{"status": status, "deliveryId": id})
	})
}

func notification(id, host string, body []byte) (Delivery, bool) {
	// JSON object keys in the publisher contract are case-sensitive.
	var metadata map[string]any
	if err := json.Unmarshal(body, &metadata); err != nil {
		return Delivery{}, false
	}
	manifest, _ := metadata["manifestUrl"].(string)
	sha, _ := metadata["sha256"].(string)
	generated, _ := metadata["generatedAt"].(string)
	u, err := url.Parse(manifest)
	if err != nil || u.Scheme != "https" || u.User != nil ||
		!validManifestHostAndPath(u, host) || !snapshotSHA.MatchString(sha) {
		return Delivery{}, false
	}
	if _, err := time.Parse(time.RFC3339Nano, generated); err != nil {
		return Delivery{}, false
	}
	return Delivery{ID: id, ManifestURL: manifest, SnapshotSHA256: sha, GeneratedAt: generated}, true
}

func validManifestHostAndPath(u *url.URL, host string) bool {
	if strings.EqualFold(u.Hostname(), host) {
		return validManifestPath(u, host)
	}
	// Hosts installed before the Release migration retain the Pages host in
	// their compose environment. Continue accepting the fixed GitHub Release
	// endpoint while the updater rolls out the new configuration.
	return strings.EqualFold(u.Hostname(), "github.com") && releaseManifestPath.MatchString(u.EscapedPath())
}

func validManifestPath(u *url.URL, host string) bool {
	if strings.EqualFold(host, "github.com") {
		return releaseManifestPath.MatchString(u.EscapedPath())
	}
	return strings.HasSuffix(u.EscapedPath(), "/snapshot-manifest.json")
}
