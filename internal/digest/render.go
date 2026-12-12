package digest

import "time"

// Header is the first line of every digest: "*Weekly digest for #team*, 5 Dec to 12 Dec".
func Header(f Facts, loc *time.Location) string {
	return ""
}

// Template writes the digest without the assistant: the header, then one
// section per non-empty list, every run linked to its page.
func Template(f Facts, publicURL string, loc *time.Location) string {
	return ""
}

// FactsText is the week as plain text for the model: one line per fact, each
// run named "run <id>", no links and no Slack markup.
func FactsText(f Facts) string {
	return ""
}

// Finish turns the model's answer into the message text: the text is escaped
// for Slack, every "run <id>" of a run in f becomes a link to it, and the
// header and a footer saying the assistant wrote it are added.
func Finish(answer string, f Facts, publicURL string, loc *time.Location) string {
	return ""
}
