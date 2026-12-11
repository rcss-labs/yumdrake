// Package redact masks sensitive values before they reach a model provider.
package redact

// Entry is one line of the per-conversation redaction map.
type Entry struct{ Placeholder, Kind, Value string }

// Redactor masks values and restores them in the answer.
type Redactor interface {
	Text(s string) string        // masks by policy kinds and always the credential kinds
	Value(v any) any             // walks maps, slices and strings
	Credentials(s string) string // credential kinds only (used when the policy says redact: false)
	Restore(s string) string
	Entries() []Entry // the map, to store
}
