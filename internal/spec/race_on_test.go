//go:build race

package spec

// raceEnabled says whether the race detector is on, which slows code down by
// an order of magnitude and makes wall-clock bounds meaningless.
const raceEnabled = true
