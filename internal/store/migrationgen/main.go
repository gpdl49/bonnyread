// Command migrationgen writes a versioned SQLite migration from the ent schema.
//
// ent never plans DROP TABLE. Pass -drop-table for each table whose ent schema
// was removed; the table must exist in the replayed migration directory and
// must no longer be part of the ent schema.
//
// Pass -rehash after renaming a migration file (for example to give it a
// version later than every existing one) to rewrite atlas.sum.
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"strings"

	"ariga.io/atlas/sql/migrate"
	atlasschema "ariga.io/atlas/sql/schema"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	_ "modernc.org/sqlite"

	entmigrate "github.com/gpdl49/bonnyread/internal/store/ent/migrate"
)

type tableList []string

func (l *tableList) String() string     { return strings.Join(*l, ",") }
func (l *tableList) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	name := flag.String("name", "first_live", "migration name")
	version := flag.String("version", "", "migration version (default: current UTC time)")
	var drops tableList
	flag.Var(&drops, "drop-table", "table to drop; repeatable; the ent schema must no longer define it")
	rehash := flag.Bool("rehash", false, "only rewrite atlas.sum for the current directory")
	flag.Parse()
	ctx := context.Background()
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
	if *rehash {
		sum, err := dir.Checksum()
		if err != nil {
			log.Fatal(err)
		}
		if err := migrate.WriteSumFile(dir, sum); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(drops) > 0 {
		if err := dropTables(ctx, dev, dir, *name, *version, drops); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *version != "" {
		log.Fatal("-version is only supported with -drop-table")
	}
	atlas, err := schema.NewMigrate(entsql.OpenDB(dialect.SQLite, dev), schema.WithDir(dir), schema.WithFormatter(migrate.DefaultFormatter), schema.WithMigrationMode(schema.ModeReplay))
	if err != nil {
		log.Fatal(err)
	}
	if err := atlas.NamedDiff(ctx, *name, entmigrate.Tables...); err != nil {
		log.Fatal(err)
	}
}

// dropTables replays the directory, checks each requested table against the
// replayed schema and the ent schema, and writes a DROP TABLE migration.
func dropTables(ctx context.Context, dev *sql.DB, dir migrate.Dir, name, version string, drops []string) error {
	driver, err := atlassqlite.Open(dev)
	if err != nil {
		return err
	}
	executor, err := migrate.NewExecutor(driver, dir, &migrate.NopRevisionReadWriter{})
	if err != nil {
		return err
	}
	if err := executor.ExecuteN(ctx, 0); err != nil {
		return fmt.Errorf("replay migrations: %w", err)
	}
	current, err := driver.InspectSchema(ctx, "", nil)
	if err != nil {
		return err
	}
	desired := make(map[string]bool, len(entmigrate.Tables))
	for _, table := range entmigrate.Tables {
		desired[table.Name] = true
	}
	changes := make([]atlasschema.Change, 0, len(drops))
	for _, drop := range drops {
		if desired[drop] {
			return fmt.Errorf("table %q is still defined by the ent schema", drop)
		}
		table, ok := current.Table(drop)
		if !ok {
			return fmt.Errorf("table %q does not exist after replaying the migration directory", drop)
		}
		changes = append(changes, &atlasschema.DropTable{T: table})
	}
	plan, err := driver.PlanChanges(ctx, name, changes)
	if err != nil {
		return err
	}
	plan.Version = version
	return migrate.NewPlanner(driver, dir, migrate.PlanFormat(migrate.DefaultFormatter)).WritePlan(plan)
}
