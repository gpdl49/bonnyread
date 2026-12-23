//go:build race

package tv

// matchTimeoutScale widens the match budget in race-instrumented builds; see
// the movie package for the measurement behind the factor.
const matchTimeoutScale = 10
