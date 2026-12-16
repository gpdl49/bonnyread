package store

import (
	"database/sql"
	"fmt"
	"github.com/jackc/pgx/v5/stdlib"
	"strings"
)

func IsPostgresDB(db *sql.DB) bool {
	_, ok := db.Driver().(*stdlib.Driver)
	return ok
}

func (tx *Tx) IsPostgres() bool { return tx.postgres }

// Bind converts question-mark parameters in portable, application-owned SQL
// that uses no literal question marks or PostgreSQL JSON operators.
func Bind(postgres bool, query string) string {
	if !postgres {
		return query
	}
	var result strings.Builder
	for i, part := range strings.Split(query, "?") {
		if i > 0 {
			fmt.Fprintf(&result, "$%d", i)
		}
		result.WriteString(part)
	}
	return result.String()
}
