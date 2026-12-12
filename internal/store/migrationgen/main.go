// Command migrationgen writes a versioned SQLite migration from the ent schema.
package main

import (
	"context"
	"database/sql"
	"flag"
	"log"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	_ "modernc.org/sqlite"

	entmigrate "github.com/gpdl49/bonnyread/internal/store/ent/migrate"
)

func main() {
	name := flag.String("name", "first_live", "migration name")
	flag.Parse()
	dev, err := sql.Open("sqlite", "file:atlas-dev?mode=memory&_pragma=foreign_keys(1)")
	if err != nil {
		log.Fatal(err)
	}
	defer dev.Close()
	dev.SetMaxOpenConns(1)
	dir, err := migrate.NewLocalDir("internal/store/migrations")
	if err != nil {
		log.Fatal(err)
	}
	atlas, err := schema.NewMigrate(entsql.OpenDB(dialect.SQLite, dev), schema.WithDir(dir), schema.WithFormatter(migrate.DefaultFormatter), schema.WithMigrationMode(schema.ModeReplay))
	if err != nil {
		log.Fatal(err)
	}
	if err := atlas.NamedDiff(context.Background(), *name, entmigrate.Tables...); err != nil {
		log.Fatal(err)
	}
}
