package importer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"
)

type RoomReviewPublication struct {
	Snapshot ImportSnapshot `json:"snapshot"`
	Coverage string         `json:"coverage"`
}

type RoomCandidate struct {
	ScheduleGroupJwID int64  `json:"scheduleGroupJwId"`
	Date              string `json:"date"`
	Weekday           int64  `json:"weekday"`
	WeekIndex         int64  `json:"weekIndex"`
	StartTime         int64  `json:"startTime"`
	EndTime           int64  `json:"endTime"`
	BeforeRoomJwID    int64  `json:"beforeRoomJwId"`
	AfterRoomJwID     int64  `json:"afterRoomJwId"`
}

type RoomReview struct {
	SectionJwID      int64                 `json:"sectionJwId"`
	SemesterJwID     int64                 `json:"semesterJwId,omitempty"`
	Before           RoomReviewPublication `json:"before"`
	After            RoomReviewPublication `json:"after"`
	Status           string                `json:"status"`
	Reason           string                `json:"reason,omitempty"`
	AmbiguousBuckets int                   `json:"ambiguousBuckets"`
	OtherBuckets     int                   `json:"otherBuckets"`
	Candidates       []RoomCandidate       `json:"roomOnlyCandidates"`
}

// ReviewRooms compares two locally saved publications. A candidate is a
// review aid for a unique, room-only difference in the selected section.
func ReviewRooms(ctx context.Context, before, after RoomReviewInput, section int64) (review RoomReview, err error) {
	if section <= 0 || section > maxSafeInteger {
		return RoomReview{}, errors.New("invalid section JW ID")
	}
	old, err := openRoomReviewSource(ctx, before, section)
	if err != nil {
		return RoomReview{}, fmt.Errorf("before publication: %w", err)
	}
	defer old.db.Close()
	next, err := openRoomReviewSource(ctx, after, section)
	if err != nil {
		return RoomReview{}, fmt.Errorf("after publication: %w", err)
	}
	defer next.db.Close()
	defer func() {
		if err != nil {
			return
		}
		if err = old.checkFile(); err != nil {
			review, err = RoomReview{}, fmt.Errorf("before publication: %w", err)
		} else if err = next.checkFile(); err != nil {
			review, err = RoomReview{}, fmt.Errorf("after publication: %w", err)
		}
	}()
	if next.stamp.Before(old.stamp) ||
		next.stamp.Equal(old.stamp) && old.snapshot.SHA256 != next.snapshot.SHA256 {
		return RoomReview{}, errors.New("after publication must follow before publication")
	}
	term := max(old.semester, next.semester)
	result := RoomReview{
		SectionJwID: section, Candidates: []RoomCandidate{},
		Before: RoomReviewPublication{old.snapshot, old.coverage(term)},
		After:  RoomReviewPublication{next.snapshot, next.coverage(term)},
	}
	if old.semester != 0 && next.semester != 0 && old.semester != next.semester {
		result.Status, result.Reason = "skipped", "semester-changed"
		return result, nil
	}
	result.SemesterJwID = term
	if result.Before.Coverage != "observed" || result.After.Coverage != "observed" {
		result.Status, result.Reason = "skipped", "section-coverage"
		return result, nil
	}
	if old.snapshot.SHA256 == next.snapshot.SHA256 {
		result.Status = "replay"
		return result, nil
	}
	previous, err := old.schedules(ctx, section)
	if err != nil {
		return RoomReview{}, fmt.Errorf("before schedules: %w", err)
	}
	upcoming, err := next.schedules(ctx, section)
	if err != nil {
		return RoomReview{}, fmt.Errorf("after schedules: %w", err)
	}
	result.compare(previous, upcoming)
	if len(result.Candidates) > 0 {
		if err := result.checkRooms(ctx, old, next); err != nil {
			return RoomReview{}, err
		}
	}
	result.Status = "compared"
	if len(result.Candidates) == 0 && result.AmbiguousBuckets == 0 && result.OtherBuckets == 0 {
		result.Status = "unchanged"
	}
	return result, nil
}

func roomBuckets(slots []ScheduleBuild) map[scheduleIdentity][]*ScheduleBuild {
	buckets := make(map[scheduleIdentity][]*ScheduleBuild, len(slots))
	for i := range slots {
		key := slots[i].key()
		key.room, key.hasRoom = 0, false
		buckets[key] = append(buckets[key], &slots[i])
	}
	return buckets
}

func equalRoomBucket(before, after []*ScheduleBuild) bool {
	if len(before) != len(after) {
		return false
	}
	if len(before) == 1 {
		return reflect.DeepEqual(before[0], after[0])
	}
	original := make(map[scheduleIdentity]*ScheduleBuild, len(before))
	for _, slot := range before {
		original[slot.key()] = slot
	}
	for _, slot := range after {
		if !reflect.DeepEqual(original[slot.key()], slot) {
			return false
		}
	}
	return true
}

func validReviewTime(value int64) bool {
	return value >= 0 && value < 2400 && value%100 < 60
}

func roomOnlyCandidate(before, after ScheduleBuild) (RoomCandidate, bool) {
	if before.RoomJwID == nil || after.RoomJwID == nil || *before.RoomJwID <= 0 || *after.RoomJwID <= 0 ||
		*before.RoomJwID == *after.RoomJwID || before.CustomPlace != nil || before.Date == nil ||
		before.Date.UTC().Format(time.DateOnly) != before.DateText || !validReviewTime(before.StartTime) ||
		!validReviewTime(before.EndTime) || before.StartTime >= before.EndTime {
		return RoomCandidate{}, false
	}
	from, to := *before.RoomJwID, *after.RoomJwID
	before.RoomJwID, after.RoomJwID = nil, nil
	if !reflect.DeepEqual(before, after) {
		return RoomCandidate{}, false
	}
	return RoomCandidate{
		ScheduleGroupJwID: before.GroupJwID, Date: before.DateText, Weekday: before.Weekday,
		WeekIndex: before.WeekIndex, StartTime: before.StartTime, EndTime: before.EndTime,
		BeforeRoomJwID: from, AfterRoomJwID: to,
	}, true
}

func (r *RoomReview) compare(before, after []ScheduleBuild) {
	left, right := roomBuckets(before), roomBuckets(after)
	for key, previous := range left {
		upcoming := right[key]
		delete(right, key)
		if equalRoomBucket(previous, upcoming) {
			continue
		}
		// Consider the whole bucket before exact matches. One unmatched
		// pair may still belong to several parallel occurrences.
		if len(upcoming) > 0 && (len(previous) > 1 || len(upcoming) > 1) {
			r.AmbiguousBuckets++
			continue
		}
		if len(upcoming) == 1 {
			if candidate, ok := roomOnlyCandidate(*previous[0], *upcoming[0]); ok {
				r.Candidates = append(r.Candidates, candidate)
				continue
			}
		}
		r.OtherBuckets++
	}
	r.OtherBuckets += len(right)
	slices.SortFunc(r.Candidates, func(a, b RoomCandidate) int {
		return cmp.Or(cmp.Compare(a.Date, b.Date), cmp.Compare(a.StartTime, b.StartTime), cmp.Compare(a.EndTime, b.EndTime),
			cmp.Compare(a.ScheduleGroupJwID, b.ScheduleGroupJwID), cmp.Compare(a.WeekIndex, b.WeekIndex),
			cmp.Compare(a.Weekday, b.Weekday), cmp.Compare(a.BeforeRoomJwID, b.BeforeRoomJwID), cmp.Compare(a.AfterRoomJwID, b.AfterRoomJwID))
	})
}

func (r *RoomReview) checkRooms(ctx context.Context, before, after *roomReviewSource) error {
	left, right := map[int64]bool{}, map[int64]bool{}
	for _, candidate := range r.Candidates {
		left[candidate.BeforeRoomJwID] = true
		right[candidate.AfterRoomJwID] = true
	}
	oldRooms, err := before.knownRooms(ctx, left)
	if err != nil {
		return fmt.Errorf("before rooms: %w", err)
	}
	newRooms, err := after.knownRooms(ctx, right)
	if err != nil {
		return fmt.Errorf("after rooms: %w", err)
	}
	r.Candidates = slices.DeleteFunc(r.Candidates, func(candidate RoomCandidate) bool {
		if oldRooms[candidate.BeforeRoomJwID] && newRooms[candidate.AfterRoomJwID] {
			return false
		}
		r.OtherBuckets++
		return true
	})
	return nil
}
