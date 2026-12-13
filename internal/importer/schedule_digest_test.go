package importer

import (
	"crypto/sha256"
	"fmt"
	"math"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestScheduleDigestLine(t *testing.T) {
	first, second, room := int64(21), int64(19), int64(70)
	base := &snapshot.ScheduleRow{LessonID: int64(901), GroupID: int64(12)}
	absent := MapSchedule(base, nil, nil)
	ordinary := &snapshot.ScheduleRow{
		LessonID: int64(901), GroupID: int64(12), Date: "2026-12-03",
		Weekday: int64(4), StartTime: int64(750), EndTime: int64(925), WeekIndex: int64(1),
		Periods: 1.5, ExerciseClass: int64(0), CustomPlace: "A&B", LessonType: "研讨",
	}
	single := MapSchedule(ordinary, &first, &room)
	conflict := MapSchedule(ordinary, &first, &room)
	ordinary.Periods, ordinary.ExerciseClass = 2.0, int64(1)
	if err := MergeSchedule(&conflict, MapSchedule(ordinary, &second, &room)); err != nil {
		t.Fatal(err)
	}
	base.Periods, base.CustomPlace, base.ExerciseClass = math.Copysign(0, -1), "a\u2028.\u2029b", false
	zero := MapSchedule(base, &second, nil)

	// Goldens from Bun's mapSchedule, mergeSchedule and importGroupDigest
	// with one schedule line in each collection.
	var digest scheduleDigest
	for _, tc := range []struct {
		name string
		slot ScheduleBuild
		hash string
	}{
		{"omitted", absent, "f13c4f62c7dd602fc2a493bf868d9a3ad6557c0a7e0d921ba254a81872eb6fc9"},
		{"source", single, "e151cb786ff8861efb403391bf448f92da37a6f878ee8e321d16a7c716c392ed"},
		{"conflict", conflict, "e2c967265000e1a85c3ec0393f35d0724b81897fc672be648e7b660d4569fad5"},
		{"zero and separators", zero, "2173ecca068e85eb57aed927826c478b95d5a0722fb7f2aaee08f2a55012cfae"},
		{"empty after reuse", absent, "f13c4f62c7dd602fc2a493bf868d9a3ad6557c0a7e0d921ba254a81872eb6fc9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line, err := tc.slot.DigestLine()
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte("[" + line + "\n]"))
			if fmt.Sprintf("%x", sum) != tc.hash {
				t.Fatalf("digest %x for %s", sum, line)
			}
			if reused, err := digest.line(&tc.slot); err != nil || reused != line {
				t.Fatalf("reused digest %s, want %s: %v", reused, line, err)
			}
		})
	}
}
