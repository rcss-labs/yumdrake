package api

// The body and answer of POST /api/v1/assistant/palette: the command palette
// sends the person's words and gets back a reading of them that only fills the
// run form. Nothing here starts a run; the person presses Run as always.

const (
	// maxPaletteTextRunes bounds the words a person may send.
	maxPaletteTextRunes = 300 //nolint:unused // the palette handler (task T4) uses it and removes this mark
	// maxPaletteCandidateJobs bounds the candidate jobs sent to the model.
	maxPaletteCandidateJobs = 200 //nolint:unused // the palette handler (task T4) uses it and removes this mark
	// paletteFillConfidence is the confidence the best valid choice needs to
	// fill the form by itself.
	paletteFillConfidence = 0.7 //nolint:unused // the palette handler (task T4) uses it and removes this mark
	// paletteFillMargin is how far the best valid choice must be above the
	// second valid one to fill the form by itself.
	paletteFillMargin = 0.2 //nolint:unused // the palette handler (task T4) uses it and removes this mark
	// actionAssistantPalette is the audit action of one palette request.
	actionAssistantPalette = "assistant.palette" //nolint:unused // the palette handler (task T4) uses it and removes this mark
)

// Outcomes of a palette answer (paletteAskResponse.Outcome): fill has one
// match, to open filled in; choose has one or two for the person to pick from;
// none has no match and Message says why in one line.
const (
	paletteFill   = "fill"   //nolint:unused // the palette handler (task T4) uses it and removes this mark
	paletteChoose = "choose" //nolint:unused // the palette handler (task T4) uses it and removes this mark
	paletteNone   = "none"   //nolint:unused // the palette handler (task T4) uses it and removes this mark
)

type paletteAskRequest struct { //nolint:unused // the palette handler (task T4) uses it and removes this mark
	Text string `json:"text"`
}

// paletteAskResponse is always 200 once the request was booked: a refusal,
// a failed provider or no valid match is outcome "none" with a message.
type paletteAskResponse struct { //nolint:unused // the palette handler (task T4) uses it and removes this mark
	Outcome string         `json:"outcome"`
	Message string         `json:"message"`
	Matches []paletteMatch `json:"matches"`
}

// paletteMatch is a validated choice: the job and environment are among the
// candidates, Inputs holds only values the job's input rules accept, and
// Selection only groups and services the job has. Everything the server could
// not accept is in Unresolved instead, never filled in.
type paletteMatch struct { //nolint:unused // the palette handler (task T4) uses it and removes this mark
	JobID       string               `json:"job_id"`
	JobTitle    string               `json:"job_title"`
	Environment string               `json:"environment"`
	Inputs      map[string]string    `json:"inputs"`
	Selection   []paletteGroupChoice `json:"selection"`
	Unresolved  []paletteUnresolved  `json:"unresolved"`
	Confidence  float64              `json:"confidence"`
}

type paletteGroupChoice struct { //nolint:unused // the palette handler (task T4) uses it and removes this mark
	Group    string   `json:"group"`
	Version  string   `json:"version"`
	Services []string `json:"services"`
}

// paletteUnresolved is a part of the reading that was not filled in. Field is
// "input <name>", "group <id>" or "service <group>/<name>".
type paletteUnresolved struct { //nolint:unused // the palette handler (task T4) uses it and removes this mark
	Field  string `json:"field"`
	Value  string `json:"value"`
	Reason string `json:"reason"`
}
