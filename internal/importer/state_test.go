package importer

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestGenerationOrdering(t *testing.T) {
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	hash := strings.Repeat("a", 64)
	current := State{GeneratedAt: now, SHA256: hash, Revision: 9}
	for _, tc := range []struct {
		name       string
		generation Generation
		unchanged  bool
		failure    error
	}{
		{"replay", Generation{now, hash, 9}, true, nil},
		{"timezone", Generation{now.In(time.FixedZone("CST", 8*3600)), hash, 9}, true, nil},
		{"new observation same bytes", Generation{now.Add(time.Hour), hash, 9}, true, nil},
		{"transform rebuild", Generation{now, hash, 10}, false, nil},
		{"stale", Generation{now.Add(-time.Second), hash, 10}, false, ErrStale},
		{"timestamp collision", Generation{now, strings.Repeat("b", 64), 9}, false, ErrConflict},
		{"revision downgrade", Generation{now.Add(time.Hour), hash, 8}, false, ErrRevision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unchanged, err := Allows(&current, tc.generation)
			if unchanged != tc.unchanged || !errors.Is(err, tc.failure) {
				t.Fatalf("%v %v", unchanged, err)
			}
		})
	}
}
