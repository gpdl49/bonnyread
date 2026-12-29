package backup

import "entgo.io/ent/dialect/sql/schema"

// SetRestoreStepHook installs a hook that runs at each named staging and
// swap step; returning an error simulates a crash at that point.
func SetRestoreStepHook(hook func(step string) error) (reset func()) {
	previous := testHookRestoreStep
	testHookRestoreStep = hook
	return func() { testHookRestoreStep = previous }
}

// SetLogicalTablesHook rewrites the table list ExportLogical writes, so a test
// can produce an export as a binary built at an older catalog schema would.
func SetLogicalTablesHook(hook func([]*schema.Table) []*schema.Table) (reset func()) {
	previous := testHookLogicalTables
	testHookLogicalTables = hook
	return func() { testHookLogicalTables = previous }
}
