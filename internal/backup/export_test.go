package backup

// SetRestoreStepHook installs a hook that runs at each named staging and
// swap step; returning an error simulates a crash at that point.
func SetRestoreStepHook(hook func(step string) error) (reset func()) {
	previous := testHookRestoreStep
	testHookRestoreStep = hook
	return func() { testHookRestoreStep = previous }
}
