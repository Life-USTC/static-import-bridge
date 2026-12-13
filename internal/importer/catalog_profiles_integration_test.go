package importer

import (
	"errors"
	"fmt"
	"os"
	"testing"

	"gorm.io/gorm"
)

func TestPostgresOfficialProfiles(t *testing.T) {
	dsn, ownerDSN := os.Getenv("BRIDGE_TEST_DATABASE_URL"), os.Getenv("BRIDGE_TEST_OWNER_DATABASE_URL")
	if dsn == "" || ownerDSN == "" {
		t.Skip("disposable PostgreSQL owner/importer not configured")
	}
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	owner, err := Open(t.Context(), ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	ownerPool, _ := owner.DB()
	defer ownerPool.Close()
	builds := []CourseBuild{
		{JwID: 5101, Code: "PROFILE", NameCN: "primary"},
		{JwID: 5102, Code: "OCCUPIED", NameCN: "owner"},
		// Course.code is indexed but not unique. Check both owners so the
		// result cannot depend on the order PostgreSQL returns them.
		{JwID: 5113, Code: "SHARED", NameCN: "first owner"},
		{JwID: 5114, Code: "SHARED", NameCN: "other owner"},
	}
	for i := range 251 {
		builds = append(builds, CourseBuild{JwID: int64(5200 + i), Code: fmt.Sprintf("PROFILE.%d", i), NameCN: "batch"})
	}
	var courseIDs map[int64]int64
	var sections []Section
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		courseIDs, err = UpsertCourses(tx, builds, nil, false)
		if err != nil {
			return err
		}
		semesters, err := UpsertSemesters(tx, []Semester{{JwID: 5103, Code: "P1", NameCN: "current"}, {JwID: 5104, Code: "P2", NameCN: "other"}})
		if err != nil {
			return err
		}
		current, other := semesters[5103], semesters[5104]
		sections = []Section{{JwID: 5105, Code: "reused", CourseID: courseIDs[5101], SemesterID: &current}, {JwID: 5106, Code: "reused", CourseID: courseIDs[5102], SemesterID: &current}, {JwID: 5107, Code: "reused", CourseID: courseIDs[5101], SemesterID: &other}, {JwID: 5108, Code: "reused", CourseID: courseIDs[5101]}}
		return tx.Create(&sections).Error
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = owner.Table("CourseAlias").Create(map[string]any{"jwId": int64(5109), "courseId": courseIDs[5101]}).Error; err != nil {
		t.Fatal(err)
	}
	profiles := CatalogProfiles{}
	for _, b := range builds {
		if b.JwID == 5102 {
			continue
		}
		profiles.Courses = append(profiles.Courses, OfficialProfile{CourseBuild: b, document: fmt.Sprintf(`{"id":%d,"code":%q,"description":"official"}`, b.JwID, b.Code)})
	}
	for _, b := range []CourseBuild{{JwID: 5109, Code: "ALIAS"}, {JwID: 5110, Code: "OCCUPIED"}, {JwID: 5111, Code: "MISSING"}} {
		profiles.Courses = append(profiles.Courses, OfficialProfile{CourseBuild: b, document: `{}`})
	}
	for _, id := range []int64{5105, 5106, 5107, 5108, 5112} {
		profiles.Sections = append(profiles.Sections, OfficialProfile{CourseBuild: CourseBuild{JwID: id, Code: "reused"}, CourseJwID: 5101, SemesterJwID: 5103, document: fmt.Sprintf(`{"id":%d,"code":"reused","courseId":5101}`, id)})
	}
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		conflicts, err := FindOfficialCourseConflicts(tx, profiles)
		if err != nil {
			return err
		}
		if len(conflicts) != 4 || !conflicts[5109] || !conflicts[5110] || !conflicts[5113] || !conflicts[5114] {
			t.Fatalf("conflicts %+v", conflicts)
		}
		stats, err := UpsertOfficialProfiles(tx, profiles, conflicts)
		if err != nil {
			return err
		}
		if stats.Courses != 252 || stats.CourseMissing != 1 || stats.CourseIdentityConflicts != 4 || stats.Sections != 1 || stats.SectionMissing != 1 || stats.SectionIdentityConflicts != 3 {
			t.Fatalf("stats %+v", stats)
		}
		// ctid changes even within one transaction if an UPDATE rewrites the row.
		var ctidBefore, ctidAfter string
		if err = tx.Table("Course").Select("ctid::text").Where("id = ?", courseIDs[5101]).Scan(&ctidBefore).Error; err != nil {
			return err
		}
		if _, err = UpsertOfficialProfiles(tx, profiles, conflicts); err != nil {
			return err
		}
		if err = tx.Table("Course").Select("ctid::text").Where("id = ?", courseIDs[5101]).Scan(&ctidAfter).Error; err != nil {
			return err
		}
		if ctidBefore != ctidAfter {
			t.Fatal("unchanged profile rewrote the row")
		}
		abort := errors.New("rollback profile update")
		if err = tx.Transaction(func(inner *gorm.DB) error {
			changed := profiles
			changed.Courses = []OfficialProfile{{CourseBuild: builds[0], document: `{"changed":true}`}}
			if _, err := UpsertOfficialProfiles(inner, changed, conflicts); err != nil {
				return err
			}
			var changedCount int64
			if err := inner.Table("Course").Where(`id = ? AND "officialProfile"->>'changed' = 'true'`, courseIDs[5101]).Count(&changedCount).Error; err != nil {
				return err
			}
			if changedCount != 1 {
				t.Fatal("changed profile was not written before rollback")
			}
			rows := []profileUpdate{
				{courseIDs[5101], `{"label":"? $1 '中文'"}`},
				{courseIDs[5101], `{"label":"duplicate"}`},
			}
			if err := updateProfiles(inner.Model(&Course{}), rows); err != nil {
				return err
			}
			var label string
			if err := inner.Model(&Course{}).Select(`"officialProfile"->>'label'`).Where("id = ?", courseIDs[5101]).Scan(&label).Error; err != nil {
				return err
			}
			if label != "? $1 '中文'" {
				t.Fatalf("first profile did not retain its text: %q", label)
			}
			return abort
		}); !errors.Is(err, abort) {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var matched int64
	if err = db.Table("Course").Where(`id = ? AND "officialProfile"->>'description' = 'official'`, courseIDs[5101]).Count(&matched).Error; err != nil || matched != 1 {
		t.Fatalf("course profile/rollback: %d %v", matched, err)
	}
	if err = db.Table("Section").Where(`id = ? AND "officialProfile" IS NOT NULL`, sections[0].ID).Count(&matched).Error; err != nil || matched != 1 {
		t.Fatalf("section profile: %d %v", matched, err)
	}
	if err = db.Table("Section").Where(`"jwId" IN ? AND "officialProfile" IS NOT NULL`, []int64{5106, 5107, 5108}).Count(&matched).Error; err != nil || matched != 0 {
		t.Fatalf("parent conflict attached profile: %d %v", matched, err)
	}
	if err = db.Table("Course").Where(`"jwId" IN ?`, []int64{5109, 5110, 5111}).Count(&matched).Error; err != nil || matched != 0 {
		t.Fatalf("profile writer inserted missing course: %d %v", matched, err)
	}
	if err = db.Table("Course").Where(`code = ? AND "officialProfile" IS NOT NULL`, "SHARED").Count(&matched).Error; err != nil || matched != 0 {
		t.Fatalf("ambiguous course code received a profile: %d %v", matched, err)
	}
}
