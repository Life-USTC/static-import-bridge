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
		if err != nil || !deliveryID.MatchString(id) || seconds < now-300 || seconds > now+300 {
			fail(400, "invalid_delivery")
			return
		}
		if r.ContentLength <= 0 || r.ContentLength > maxBody {
			fail(413, "invalid_content_length")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			fail(400, "invalid_delivery")
			return
		}
		if !hmac.Equal([]byte(r.Header.Get("X-Static-Import-Signature")), []byte(Signature(secret, timestamp, id, body))) {
			fail(401, "invalid_signature")
			return
		}
		var metadata struct {
			ManifestURL string `json:"manifestUrl"`
			SHA256      string `json:"sha256"`
			GeneratedAt string `json:"generatedAt"`
		}
		if err := json.Unmarshal(body, &metadata); err != nil {
			fail(400, "invalid_delivery")
			return
		}
		u, err := url.Parse(metadata.ManifestURL)
		if err != nil || u.Scheme != "https" || u.Hostname() != host || u.User != nil || !strings.HasSuffix(u.Path, "/snapshot-manifest.json") || !snapshotSHA.MatchString(metadata.SHA256) {
			fail(400, "invalid_delivery")
			return
		}
		if _, err := time.Parse(time.RFC3339Nano, metadata.GeneratedAt); err != nil {
			fail(400, "invalid_delivery")
			return
		}
		status, err := queue.Enqueue(r.Context(), Delivery{ID: id, ManifestURL: metadata.ManifestURL, SnapshotSHA256: metadata.SHA256, GeneratedAt: metadata.GeneratedAt})
		if err == errDeliveryConflict {
			fail(409, "delivery_conflict")
			return
		}
		if err != nil {
			fail(503, "queue_unavailable")
			return
		}
		jsonResponse(w, 202, map[string]string{"status": status, "deliveryId": id})
	})
}
