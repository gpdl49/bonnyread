//go:build race

package movie

// matchTimeoutScale widens the match budget in race-instrumented builds,
// which only ./scripts/check produces. The race detector slows regexp2
// matching about 30x, so a linear rule that needs 3 ms on a 4 KiB title
// can take over 100 ms per match, and more than 250 ms when the test
// binary competes for CPU. Exponential backtracking still exceeds the
// scaled budget. Production builds keep the 250 ms budget.
//
// The factor was 10 (2.5 s), but app tests under -race in CI still timed out
// parsing a short TV pack title (TestTVSeasonSearchRecommendations): with
// the runner saturated, regexp2's background clock lags and a match can
// expire early. 10 s keeps that from happening, and a pathological pattern
// still stops.
const matchTimeoutScale = 40
