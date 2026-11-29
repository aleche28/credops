package store

import (
	"database/sql"
	"time"
)

// nullString binds "" as NULL, for the optional text columns.
func nullString(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

// nullTime binds the zero time as NULL and any other time as Unix seconds.
func nullTime(t time.Time) sql.NullInt64 {
	return sql.NullInt64{Int64: t.Unix(), Valid: !t.IsZero()}
}
