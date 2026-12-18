package k8s

// toolkit is the set of functions the leg calls to make the task scripts and
// to read what the tasks keep. The executor holds it, so tests swap it for
// their own without any shared state.
type toolkit struct {
	InspectScript func(ScriptInput) (string, error)
	ActScript     func(ScriptInput) (string, error)
	CleanupScript func(ScriptInput) (string, error)
	ParseReport   func([]byte) (map[string]string, error)
	ParseObjects  func([]byte) ([]Object, bool, error)
}

func realToolkit() toolkit {
	return toolkit{
		InspectScript: InspectScript, ActScript: ActScript, CleanupScript: CleanupScript,
		ParseReport: ParseReport, ParseObjects: ParseObjects,
	}
}
