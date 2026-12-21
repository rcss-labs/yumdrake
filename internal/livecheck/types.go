package livecheck

import "time"

// Health is how the service is doing right now. A section that could not be
// read carries an AWS error code in its Error field and is otherwise empty;
// the other section is unaffected. A service with neither an ECS service nor a
// Lambda function in the environment has neither section.
type Health struct {
	ECS    *ECSHealth     `json:"ecs"`
	Lambda []LambdaHealth `json:"lambda"`
	ReadAt time.Time      `json:"read_at"`
}

// ECSHealth is one ECS service.
type ECSHealth struct {
	Error       string       `json:"error"`
	Status      string       `json:"status"`
	Desired     int32        `json:"desired"`
	Running     int32        `json:"running"`
	Pending     int32        `json:"pending"`
	Deployments []Deployment `json:"deployments"`
	// CircuitBreaker is the service's deployment circuit breaker; nil when it has none.
	CircuitBreaker *CircuitBreaker `json:"circuit_breaker"`
	// RolledBack: a deployment failed and the service now runs a different
	// task definition than the failed one, so ECS (or someone) went back.
	RolledBack bool    `json:"rolled_back"`
	Events     []Event `json:"events"`
}

// Deployment is one ECS deployment of the service.
type Deployment struct {
	ID                 string    `json:"id"`
	Status             string    `json:"status"` // PRIMARY, ACTIVE, INACTIVE
	RolloutState       string    `json:"rollout_state"`
	RolloutStateReason string    `json:"rollout_state_reason"`
	TaskDefinition     string    `json:"task_definition"` // family:revision
	Desired            int32     `json:"desired"`
	Running            int32     `json:"running"`
	Pending            int32     `json:"pending"`
	Failed             int32     `json:"failed"`
	CreatedAt          time.Time `json:"created_at"`
}

// CircuitBreaker is the deployment circuit breaker setting.
type CircuitBreaker struct {
	Enabled  bool `json:"enabled"`
	Rollback bool `json:"rollback"`
}

// Event is one ECS service event.
type Event struct {
	At      time.Time `json:"at"`
	Message string    `json:"message"`
}

// LambdaHealth is one Lambda function.
type LambdaHealth struct {
	Function string `json:"function"`
	Region   string `json:"region"`
	Error    string `json:"error"`
	// State and LastUpdateStatus are Lambda's own words (Active, Failed,
	// InProgress ...); the reason fields are its codes and messages.
	State                  string  `json:"state"`
	StateReason            string  `json:"state_reason"`
	LastUpdateStatus       string  `json:"last_update_status"`
	LastUpdateStatusReason string  `json:"last_update_status_reason"`
	Runtime                string  `json:"runtime"`
	Version                string  `json:"version"`
	LastModified           string  `json:"last_modified"`
	Aliases                []Alias `json:"aliases"`
	// Metrics covers the last 60 minutes; nil when it could not be read, with
	// MetricsError saying why.
	Metrics      *LambdaMetrics `json:"metrics"`
	MetricsError string         `json:"metrics_error"`
}

// Alias is a Lambda alias and where it points.
type Alias struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// Additional is the version that takes part of the traffic and its weight, when the alias shifts.
	AdditionalVersion string  `json:"additional_version"`
	AdditionalWeight  float64 `json:"additional_weight"`
}

// LambdaMetrics are the CloudWatch numbers of the last hour.
type LambdaMetrics struct {
	Invocations   float64 `json:"invocations"`
	Errors        float64 `json:"errors"`
	Throttles     float64 `json:"throttles"`
	DurationP95Ms float64 `json:"duration_p95_ms"`
}

// StoppedTasks are the most recent stopped tasks of the ECS service.
type StoppedTasks struct {
	Error  string        `json:"error"`
	Tasks  []StoppedTask `json:"tasks"`
	ReadAt time.Time     `json:"read_at"`
}

// StoppedTask is one stopped task.
type StoppedTask struct {
	ID             string             `json:"id"`
	TaskDefinition string             `json:"task_definition"`
	StopCode       string             `json:"stop_code"`
	StoppedReason  string             `json:"stopped_reason"`
	CreatedAt      time.Time          `json:"created_at"`
	StartedAt      *time.Time         `json:"started_at"`
	StoppedAt      *time.Time         `json:"stopped_at"`
	Containers     []StoppedContainer `json:"containers"`
}

// StoppedContainer is one container of a stopped task; ExitCode is nil when
// the container never ran.
type StoppedContainer struct {
	Name     string `json:"name"`
	ExitCode *int32 `json:"exit_code"`
	Reason   string `json:"reason"`
}

// LogQuery is what to read from the logs. Zero Minutes and Lines mean the
// defaults (15 and 50); anything outside 1-60 minutes, 1-100 lines or a Match
// over 200 characters is ErrBadQuery.
type LogQuery struct {
	Minutes    int
	Lines      int
	ErrorsOnly bool
	// Match keeps the lines that contain this text (case-sensitive).
	Match string
}

// LogResult is the newest lines, oldest first.
type LogResult struct {
	Error  string    `json:"error"`
	Groups []string  `json:"groups"`
	Lines  []LogLine `json:"lines"`
	// Truncated: more lines matched than are returned (the line limit, the
	// byte limit or the page limit cut the answer).
	Truncated bool `json:"truncated"`
	// WindowNotReached: the page limit ended the read before the end of the
	// window, so the lines are the oldest of the window, not the newest.
	// Narrow the window or add a match to see the end of it.
	WindowNotReached bool      `json:"window_not_reached"`
	ReadAt           time.Time `json:"read_at"`
}

// LogLine is one log event.
type LogLine struct {
	At      time.Time `json:"at"`
	Group   string    `json:"group"`
	Stream  string    `json:"stream"`
	Message string    `json:"message"`
}
