package store

import (
	"encoding/json"
	"time"
)

// AssistantPeriod is the half-open range [From, To) of the assistant's usage
// screens; Zone is the time zone its days are counted in (the installation's
// default time zone).
type AssistantPeriod struct {
	From time.Time
	To   time.Time
	Zone string
}

// AssistantUsageTotals sums the assistant_requests that started in a period.
// Outcomes holds every outcome (open, done, error, cancelled, budget, timeout),
// zero when none. MedianSeconds and P90Seconds are over the requests that
// ended; both are 0 when none did.
type AssistantUsageTotals struct {
	Answers       int64
	UnitsIn       int64
	UnitsOut      int64
	CostMicros    int64
	ActivePeople  int64
	Outcomes      map[string]int64
	MedianSeconds float64
	P90Seconds    float64
	// MaxUnitsAnswer is the most units (in plus out) one answer of the period used.
	MaxUnitsAnswer int64
}

// AssistantDayUsage is one local day of a period. Day is 00:00 of that day in
// the period's zone; every day of the period is present, with zeros.
type AssistantDayUsage struct {
	Day        time.Time
	Answers    int64
	Units      int64
	CostMicros int64
}

// AssistantTaskUsage is the use of one task (assistantproxy.Task*) in a period.
type AssistantTaskUsage struct {
	Task       string
	Answers    int64
	CostMicros int64
}

// AssistantModelUsage is the use of one model by one task in a period. The model
// slot (fast or deep) follows from the task; the caller works it out.
type AssistantModelUsage struct {
	Task       string
	Model      string
	Answers    int64
	UnitsIn    int64
	UnitsOut   int64
	CostMicros int64
}

// AssistantCardUsage counts the cards of one kind created in a period, how many
// a person opened to review, and how many they used.
type AssistantCardUsage struct {
	Kind      string
	Suggested int64
	Used      int64
	Opened    int64
}

// AssistantReadCount counts the assistant.read audit entries of one route
// pattern (audit detail "route") in a period.
type AssistantReadCount struct {
	Route string
	Count int64
}

// AssistantPersonUsage is one person who asked at least once in a period.
// UnitsToday counts from the start of today, whatever the period; LimitHits
// counts the period's requests with outcome "budget". Groups are the names of
// the person's groups, sorted.
type AssistantPersonUsage struct {
	UserID     int64
	Name       string
	Email      string
	Groups     []string
	Answers    int64
	CostMicros int64
	UnitsToday int64
	LimitHits  int64
	LastAt     time.Time
}

// AssistantGroupUsage is one group with at least one member. Members counts
// its distinct members who are not disabled; Active counts those who asked in
// the period; TopTask is the task with most answers, "" when none.
type AssistantGroupUsage struct {
	GroupID    int64
	Name       string
	Members    int64
	Active     int64
	Answers    int64
	CostMicros int64
	LimitHits  int64
	TopTask    string
}

// AssistantActivityRow is one request for the activity list. Name is "Deleted
// user #<id>" when the person's account is gone. Reads counts its
// assistant.read audit entries; CardUsed is the kind of the card used from it,
// "" when none.
type AssistantActivityRow struct {
	RequestID  string
	UserID     int64
	Name       string
	Email      string // "" when the user no longer exists
	StartedAt  time.Time
	EndedAt    *time.Time
	Task       string
	Provider   string
	Model      string
	Context    json.RawMessage
	Reads      int64
	UnitsIn    int64
	UnitsOut   int64
	CostMicros int64
	Outcome    string
	CardUsed   string
	Feedback   int
}

// AssistantActivityFilter selects activity rows: requests that started in
// [From, To), optionally of one outcome and one person, newest first. A
// non-nil Before continues after the row (Before, BeforeID). Limit is 1..500.
type AssistantActivityFilter struct {
	From     time.Time
	To       time.Time
	Outcome  string
	UserID   int64
	Before   *time.Time
	BeforeID string
	Limit    int
}
