package importer

import (
	"database/sql/driver"

	"github.com/jackc/pgx/v5/pgtype"
)

// TextArray uses the driver's array codec. A plain slice is expanded into SQL
// scalar parameters by GORM rather than bound as one PostgreSQL array value.
type TextArray []string

func (a TextArray) Value() (driver.Value, error) {
	data, err := pgtype.NewMap().Encode(pgtype.TextArrayOID, pgtype.TextFormatCode, []string(a), nil)
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, nil
	}
	return string(data), nil
}
func (a *TextArray) Scan(src any) error {
	var values []string
	if err := pgtype.NewMap().SQLScanner(&values).Scan(src); err != nil {
		return err
	}
	*a = values
	return nil
}
