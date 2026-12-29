//go:build race

package dotnetregex

// timeoutScale widens the match budget in race-instrumented builds, which
// only ./scripts/check produces. The race detector slows regexp2 matching
// about 30x. Exponential backtracking still exceeds the scaled budget.
// Production builds keep the 100 ms budget of PRF-099.
const timeoutScale = 10
