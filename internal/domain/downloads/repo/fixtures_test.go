package repo

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/riverdriver/riversqlite"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func eachDatabase(t *testing.T, test func(*testing.T, store.DatabaseConfig)) {
	t.Run("sqlite", func(t *testing.T) { test(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { test(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

type blackholeTestJob struct {
	Target string `json:"target"`
}

func (blackholeTestJob) Kind() string { return "sqlite_conformance" }

type blackholeTestWorker struct {
	river.WorkerDefaults[blackholeTestJob]
}

func (*blackholeTestWorker) Work(context.Context, *river.Job[blackholeTestJob]) error {
	panic("the test claims jobs directly")
}

func claimBlackholeJob(t *testing.T, ctx context.Context, db *store.Store) *river.Job[blackholeTestJob] {
	t.Helper()
	var driver riverdriver.Driver[*sql.Tx] = riversqlite.New(db.State.DB)
	if db.IsPostgres() {
		driver = riverdatabasesql.New(db.State.DB)
	}
	now := time.Now().UTC().Add(time.Second)
	result, err := driver.GetExecutor().JobGetAvailable(ctx, &riverdriver.JobGetAvailableParams{
		ClientID: "conformance", Queue: river.QueueDefault, MaxToLock: 1, MaxAttemptedBy: 5, Now: &now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Jobs) != 1 {
		t.Fatalf("claimed %d jobs, want 1", len(result.Jobs))
	}
	return &river.Job[blackholeTestJob]{JobRow: result.Jobs[0]}
}
