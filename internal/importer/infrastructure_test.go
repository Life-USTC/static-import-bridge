package importer

import "testing"

func TestCampusSourcePriorityAndFallback(t *testing.T) {
	code := "E"
	english := "East"
	records := []CampusOccurrence{
		{202401, "building", Campus{JwID: 1, NameCN: "旧名称", NameEN: &english, Code: &code}},
		{202501, "building", Campus{JwID: 1, NameCN: "建筑校区"}},
		{202501, "catalog", Campus{JwID: 1, NameCN: "目录校区"}},
	}
	for _, input := range [][]CampusOccurrence{records, {records[2], records[0], records[1]}} {
		campuses, err := SelectCampuses(input)
		if err != nil || len(campuses) != 1 {
			t.Fatalf("%+v %v", campuses, err)
		}
		if campuses[0].NameCN != "目录校区" || campuses[0].NameEN == nil || *campuses[0].NameEN != english || campuses[0].Code == nil || *campuses[0].Code != code {
			t.Fatalf("selected %+v", campuses[0])
		}
	}
	if _, err := SelectCampuses(append(records, CampusOccurrence{202501, "catalog", Campus{JwID: 1, NameCN: "冲突名称"}})); err == nil {
		t.Fatal("conflicting campus metadata accepted")
	}
}
