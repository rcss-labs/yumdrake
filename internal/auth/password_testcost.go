//go:build integration || e2e

package auth

// fastTestHashCost is the cheapest cost parseHash accepts. Under the race
// detector a production-cost hash takes about a second, and every API
// integration test hashes at least one password, so test binaries that only
// need working passwords use this one instead.
var fastTestHashCost = hashCost{memoryKiB: 8, iterations: 1, threads: 1}

// UseFastHashesForTests makes new hashes (and the dummy hash) in this test
// process cheap. It exists only in integration and end-to-end test builds.
// Stored hashes keep their own cost, so verification is unaffected.
func UseFastHashesForTests() { currentHashCost.Store(&fastTestHashCost) }

// UseProductionHashesForTests restores the production cost until the
// returned function is called. Tests whose behaviour depends on how long a
// password check takes (concurrency limits, equal timing) use it; they must
// not run in parallel with tests that rely on the other cost.
func UseProductionHashesForTests() (restore func()) {
	previous := currentHashCost.Swap(&productionHashCost)
	return func() { currentHashCost.Store(previous) }
}
