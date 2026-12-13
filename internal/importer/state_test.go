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
		{"within same millisecond", Generation{now.Add(999 * time.Microsecond), hash, 9}, true, nil},
		{"new timestamp same digest", Generation{now.Add(time.Millisecond), hash, 9}, false, ErrIdentity},
		{"relabelled rebuild", Generation{now.Add(time.Hour), hash, 11}, false, ErrIdentity},
		{"new timestamp new digest", Generation{now.Add(time.Hour), strings.Repeat("b", 64), 9}, false, nil},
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

func TestUnsafeTransformRevision(t *testing.T) {
	tooLarge := maxSafeInteger + 1
	if int64(int(tooLarge)) != tooLarge {
		t.Skip("int range already excludes unsafe revisions")
	}
	if _, err := Allows(nil, Generation{time.Unix(1, 0), strings.Repeat("a", 64), int(tooLarge)}); err == nil {
		t.Fatal("accepted an unsafe revision")
	}
}

func TestOlderTransformCannotReplayNewerState(t *testing.T) {
	current := State{GeneratedAt: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), SHA256: strings.Repeat("a", 64), Revision: 11}
	for _, revision := range []int{9, 10} {
		incoming := Generation{current.GeneratedAt.Add(time.Hour), strings.Repeat("b", 64), revision}
		if unchanged, err := Allows(&current, incoming); unchanged || !errors.Is(err, ErrRevision) {
			t.Fatalf("accepted revision %d after 11: %v, %v", revision, unchanged, err)
		}
	}
}
