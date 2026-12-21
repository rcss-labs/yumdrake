package api

// assistantAllowed is the list of routes the assistant's delegated token may
// read: a request made with it is refused (403) on any pattern not listed
// here, and on any method but GET and HEAD. A route added later is therefore
// refused by default. Not listed on purpose: tokens, runs/{id}/events, cli/*,
// the other admin/* routes, system/health and the assistant routes themselves.
// The gate that enforces it is in assistant_gate.go.
var assistantAllowed = map[string]bool{
	"GET /api/v1/me":                        true,
	"GET /api/v1/inventory":                 true,
	"GET /api/v1/inventory/services/{name}": true,
	"GET /api/v1/folders":                   true,
	"GET /api/v1/jobs":                      true,
	"GET /api/v1/jobs/{id}":                 true,
	"GET /api/v1/jobs/{id}/versions":        true,
	"GET /api/v1/jobs/{id}/triggers":        true,
	"GET /api/v1/jobs/{id}/triggers/{name}": true,
	"GET /api/v1/runs":                      true,
	"GET /api/v1/runs/{id}":                 true,
	"GET /api/v1/runs/{id}/log":             true,
	"GET /api/v1/runs/{id}/plan":            true,
	"GET /api/v1/runs/{id}/changes":         true,
	"GET /api/v1/runs/{id}/blockers":        true,
	"GET /api/v1/approvals":                 true,
	"GET /api/v1/step-approvals":            true,
	"GET /api/v1/runs/{id}/step-approvals":  true,
	"GET /api/v1/queue":                     true,
	"GET /api/v1/freezes":                   true,
	"GET /api/v1/schedules":                 true,
	"GET /api/v1/schedules/{id}":            true,
	"GET /api/v1/analytics/overview":        true,
	"GET /api/v1/versions/running":          true,
	"GET /api/v1/services/{name}":           true,
	// The live reads of one service in one environment (assistantServiceEnvPatterns).
	"GET /api/v1/services/{name}/live/health":        true,
	"GET /api/v1/services/{name}/live/stopped-tasks": true,
	"GET /api/v1/services/{name}/live/logs":          true,
	"GET /api/v1/settings/general":                   true,
	"GET /api/v1/admin/audit":                        true,
}
