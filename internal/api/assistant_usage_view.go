package api

import "time"

// The JSON of the administrator's assistant usage screens. Money is US dollars
// (cost_micros / 1e6); days are "YYYY-MM-DD" in the installation's time zone.

// Period keys of ?period=; the default is this_month.
const (
	periodThisMonth = "this_month"
	periodLastMonth = "last_month"
	period7Days     = "7d"
	period30Days    = "30d"
)

// Alert kinds.
const (
	alertLimitReached = "limit_reached" // a person's answers were refused by the daily or monthly limit 3+ times in the last 7 days
	alertErrorBurst   = "error_burst"   // one day holds 10+ errors and at least half the period's errors
	alertOverPace     = "over_pace"     // this month's projected spend is over the monthly cap
	alertPriceMissing = "price_missing" // a model has no known price, so its usage is booked without a cost
	alertPriceStale   = "price_stale"   // a model's price was last looked up more than 48 hours ago
)

type assistantUsagePeriod struct {
	Key  string `json:"key"`
	From string `json:"from"` // first day, inclusive
	To   string `json:"to"`   // last day, inclusive
}

type assistantUsageTotalsView struct {
	Answers          int64   `json:"answers"`
	Finished         int64   `json:"finished"`
	CostUSD          float64 `json:"cost_usd"`
	UnitsIn          int64   `json:"units_in"`
	UnitsOut         int64   `json:"units_out"`
	ActivePeople     int64   `json:"active_people"`
	GrantedPeople    int64   `json:"granted_people"`
	CostPerAnswerUSD float64 `json:"cost_per_answer_usd"`
	UnitsPerAnswer   int64   `json:"units_per_answer"`
	MedianSeconds    float64 `json:"median_seconds"`
	P90Seconds       float64 `json:"p90_seconds"`
	// MaxUnitsAnswer is the most units one answer of the period used.
	MaxUnitsAnswer int64 `json:"max_units_answer"`
}

type assistantUsageDay struct {
	Day     string  `json:"day"`
	Answers int64   `json:"answers"`
	Units   int64   `json:"units"`
	CostUSD float64 `json:"cost_usd"`
}

type assistantTaskRow struct {
	Task    string  `json:"task"`
	Answers int64   `json:"answers"`
	CostUSD float64 `json:"cost_usd"`
}

// assistantModelRow is the use of one model slot's model: fast or deep, with
// the digest and palette counted as fast.
type assistantModelRow struct {
	Slot     string  `json:"slot"`
	Model    string  `json:"model"`
	Answers  int64   `json:"answers"`
	CostUSD  float64 `json:"cost_usd"`
	UnitsIn  int64   `json:"units_in"`
	UnitsOut int64   `json:"units_out"`
}

type assistantCardRow struct {
	Kind      string `json:"kind"`
	Suggested int64  `json:"suggested"`
	Opened    int64  `json:"opened"`
	Used      int64  `json:"used"`
}

// assistantReadsView splits the assistant.read entries by what was read.
type assistantReadsView struct {
	Total       int64 `json:"total"`
	Logs        int64 `json:"logs"`
	Runs        int64 `json:"runs"`
	Definitions int64 `json:"definitions"` // jobs, environments, inventory
	Other       int64 `json:"other"`
}

type assistantPersonRow struct {
	UserID     int64     `json:"user_id"`
	Name       string    `json:"name"`
	Email      string    `json:"email"`
	Groups     []string  `json:"groups"`
	Answers    int64     `json:"answers"`
	CostUSD    float64   `json:"cost_usd"`
	UnitsToday int64     `json:"units_today"`
	LimitHits  int64     `json:"limit_hits"`
	LastAt     time.Time `json:"last_at"`
}

type assistantGroupRow struct {
	GroupID   int64   `json:"group_id"`
	Name      string  `json:"name"`
	Members   int64   `json:"members"`
	Active    int64   `json:"active"`
	Answers   int64   `json:"answers"`
	CostUSD   float64 `json:"cost_usd"`
	LimitHits int64   `json:"limit_hits"`
	TopTask   string  `json:"top_task"`
}

type assistantAlert struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"` // "warning" or "error"
	UserID   int64  `json:"user_id,omitempty"`
	Name     string `json:"name,omitempty"`
	Day      string `json:"day,omitempty"`
	Count    int64  `json:"count,omitempty"`
	// ProjectedUSD is set on over_pace.
	ProjectedUSD float64 `json:"projected_usd,omitempty"`
	// Slot and Model are set on the price alerts.
	Slot  string `json:"slot,omitempty"`
	Model string `json:"model,omitempty"`
}

// assistantUsageView is the answer of GET /api/v1/admin/assistant/usage.
type assistantUsageView struct {
	Period       assistantUsagePeriod     `json:"period"`
	MonthlyCap   float64                  `json:"monthly_cap_usd"`
	DailyLimit   int64                    `json:"daily_limit_units"`
	ProjectedUSD *float64                 `json:"projected_usd"` // this_month only
	Totals       assistantUsageTotalsView `json:"totals"`
	Outcomes     map[string]int64         `json:"outcomes"`
	Days         []assistantUsageDay      `json:"days"`
	Tasks        []assistantTaskRow       `json:"tasks"`
	Models       []assistantModelRow      `json:"models"`
	Cards        []assistantCardRow       `json:"cards"`
	Reads        assistantReadsView       `json:"reads"`
	People       []assistantPersonRow     `json:"people"`
	Groups       []assistantGroupRow      `json:"groups"`
	Alerts       []assistantAlert         `json:"alerts"`
	// Estimate is this month's cost projected to its end, whatever the period.
	Estimate assistantEstimate `json:"estimate"`
}

// assistantSubjectUsageView is the answer of GET .../usage/people/{id} and
// .../usage/groups/{id}: one person's or one group's days and tasks.
// MemberCosts is set for a group only: its members' spend, most first.
type assistantSubjectUsageView struct {
	Period      assistantUsagePeriod `json:"period"`
	Days        []assistantUsageDay  `json:"days"`
	Tasks       []assistantTaskRow   `json:"tasks"`
	MemberCosts []assistantPersonRow `json:"member_costs,omitempty"`
}

type assistantActivityItem struct {
	RequestID string     `json:"request_id"`
	UserID    int64      `json:"user_id"`
	Name      string     `json:"name"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Task      string     `json:"task"`
	Provider  string     `json:"provider"`
	Model     string     `json:"model"`
	RunID     int64      `json:"run_id,omitempty"`
	JobID     int64      `json:"job_id,omitempty"`
	Reads     int64      `json:"reads"`
	Units     int64      `json:"units"`
	CostUSD   float64    `json:"cost_usd"`
	Outcome   string     `json:"outcome"`
	CardUsed  string     `json:"card_used"`
}

// assistantActivityView is the answer of GET /api/v1/admin/assistant/activity;
// Next is the cursor for ?before=, "" on the last page.
type assistantActivityView struct {
	Items []assistantActivityItem `json:"items"`
	Next  string                  `json:"next"`
}
