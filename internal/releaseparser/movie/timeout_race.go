//go:build race

package movie

// matchTimeoutScale widens the match budget in race-instrumented builds,
// which only ./scripts/check produces. The race detector slows regexp2
// matching about 30x, so a linear rule that needs 3 ms on a 4 KiB title
// can take over 100 ms per match, and more than 250 ms when the test
// binary competes for CPU. Exponential backtracking still exceeds the
// scaled budget. Production builds keep the 250 ms budget.
const matchTimeoutScale = 10
