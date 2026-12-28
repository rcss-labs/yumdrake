package runner

import "testing"

type countingSink struct {
	LineSink
	queued map[int64]int
}

func (s countingSink) Queued(legID int64) int { return s.queued[legID] }

func TestLegEnvSaysHowManyLogLinesWaitWhenTheSinkCanCount(t *testing.T) {
	var env Env = &legEnv{sink: countingSink{queued: map[int64]int{7: 123}}}
	env.(*legEnv).leg.ID = 7
	lines, known := env.(LogBacklogger).LogBacklog()
	if !known || lines != 123 {
		t.Errorf("LogBacklog = %d, %v", lines, known)
	}
	var plain Env = &legEnv{sink: nil}
	if _, known := plain.(LogBacklogger).LogBacklog(); known {
		t.Error("a sink that cannot count must not claim to know")
	}
}
