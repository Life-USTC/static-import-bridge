package importer

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type CatalogState struct {
	Source string `gorm:"column:source;primaryKey"`
	Digest string `gorm:"column:digest"`
}

func (CatalogState) TableName() string { return "OfficialCatalogState" }

type RelatedCatalogStats struct {
	Substitutions *int   `json:"substitutions,omitempty"`
	GroupSources  *int   `json:"groupSources,omitempty"`
	GroupPaths    *int64 `json:"groupPaths,omitempty"`
	GroupMembers  *int64 `json:"groupMembers,omitempty"`
	StudyPlans    *int   `json:"studyPlans,omitempty"`
	PublicModules *int   `json:"publicModules,omitempty"`
}

func orderedCatalogRecords(rows []CatalogRecord) ([]CatalogRecord, string, error) {
	ordered := append([]CatalogRecord(nil), rows...)
	comparer := collate.New(language.English)
	slices.SortStableFunc(ordered, func(a, b CatalogRecord) int { return comparer.CompareString(a.Key, b.Key) })
	hash := sha256.New()
	for _, row := range ordered {
		encoded, err := encodeProfileJSON(row)
		if err != nil {
			return nil, "", err
		}
		hash.Write([]byte(encoded))
		hash.Write([]byte{'\n'})
	}
	return ordered, fmt.Sprintf("%x", hash.Sum(nil)), nil
}

// Replacement and its digest commit together in the caller's import transaction.
func replaceCatalogSource(tx *gorm.DB, source string, rows []CatalogRecord) error {
	if rows == nil {
		return nil
	}
	if len(rows) == 0 {
		return fmt.Errorf("empty official catalog source %s", source)
	}
	keys := map[string]bool{}
	for _, row := range rows {
		if row.Source != source || keys[row.Key] {
			return fmt.Errorf("invalid or duplicate %s record identity %s", source, row.Key)
		}
		keys[row.Key] = true
	}
	ordered, digest, err := orderedCatalogRecords(rows)
	if err != nil {
		return err
	}
	var current CatalogState
	err = tx.Where("source = ?", source).Take(&current).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if err == nil && current.Digest == digest {
		return nil
	}
	if err = tx.Where("source = ?", source).Delete(&CatalogRecord{}).Error; err != nil {
		return err
	}
	if err = tx.CreateInBatches(&ordered, 25).Error; err != nil {
		return err
	}
	state := CatalogState{Source: source, Digest: digest}
	return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "source"}}, DoUpdates: clause.AssignmentColumns([]string{"digest"})}).Create(&state).Error
}
func ReplaceRelatedCatalog(tx *gorm.DB, catalog RelatedCatalog) (RelatedCatalogStats, error) {
	var stats RelatedCatalogStats
	if err := replaceCatalogSource(tx, "substitution", catalog.Rules); err != nil {
		return stats, err
	}
	if catalog.Rules != nil {
		count := len(catalog.Rules)
		stats.Substitutions = &count
	}
	if catalog.Directory != nil {
		if err := replaceCatalogSource(tx, "directory", catalog.Directory.Records); err != nil {
			return stats, err
		}
		count := len(catalog.Directory.Records)
		stats.GroupSources, stats.GroupPaths, stats.GroupMembers = &count, &catalog.Directory.GroupPaths, &catalog.Directory.GroupMembers
	}
	if err := replaceCatalogSource(tx, "program", catalog.Programs); err != nil {
		return stats, err
	}
	if catalog.Programs != nil {
		plans, modules := 0, 0
		for _, record := range catalog.Programs {
			if strings.HasPrefix(record.Key, "plan/") {
				plans++
			}
			if strings.HasPrefix(record.Key, "module/") {
				modules++
			}
		}
		stats.StudyPlans, stats.PublicModules = &plans, &modules
	}
	return stats, nil
}
