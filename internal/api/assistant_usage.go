package api

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantprices"
	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	activityDefaultLimit = 50
	activityMaxLimit     = 500
)

// usageScope is what every usage handler needs: the period, the zone, and the
// assistant settings.
type usageScope struct {
	period   store.AssistantPeriod
	view     assistantUsagePeriod
	zone     string
	settings store.AssistantSettings
	now      time.Time
}

// loadUsageScope reads the settings and the time zone and resolves ?period=.
// It writes the error response itself and reports whether the handler may go on.
func (s *server) loadUsageScope(w http.ResponseWriter, r *http.Request) (usageScope, bool) {
	ctx := r.Context()
	settings, err := store.LoadAssistantSettings(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return usageScope{}, false
	}
	general, err := store.LoadGeneralSettings(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return usageScope{}, false
	}
	now := s.Now()
	key := r.URL.Query().Get("period")
	switch key {
	case "", periodThisMonth, periodLastMonth, period7Days, period30Days:
	default:
		invalid(w, "period must be this_month, last_month, 7d or 30d")
		return usageScope{}, false
	}
	period, view, err := resolveUsagePeriod(key, now, general.DefaultTimezone)
	if err != nil {
		s.internalError(w, r, err)
		return usageScope{}, false
	}
	return usageScope{period: period, view: view, zone: general.DefaultTimezone, settings: settings, now: now}, true
}

func dollars(micros int64) float64 { return float64(micros) / 1e6 }

func dayViews(days []store.AssistantDayUsage) []assistantUsageDay {
	out := make([]assistantUsageDay, 0, len(days))
	for _, day := range days {
		out = append(out, assistantUsageDay{
			Day: day.Day.Format(usageDayLayout), Answers: day.Answers, Units: day.Units, CostUSD: dollars(day.CostMicros),
		})
	}
	return out
}

func taskViews(tasks []store.AssistantTaskUsage) []assistantTaskRow {
	out := make([]assistantTaskRow, 0, len(tasks))
	for _, task := range tasks {
		out = append(out, assistantTaskRow{Task: task.Task, Answers: task.Answers, CostUSD: dollars(task.CostMicros)})
	}
	return out
}

// modelViews adds up the task and model rows by slot and model, most cost
// first. A task without a slot (the weekly digest, the palette) runs on the
// fast model.
func modelViews(models []store.AssistantModelUsage) []assistantModelRow {
	type key struct{ slot, model string }
	index := map[key]int{}
	micros := map[key]int64{}
	out := make([]assistantModelRow, 0, len(models))
	for _, m := range models {
		slot, ok := assistantproxy.SlotFor(m.Task)
		if !ok {
			slot = assistantproxy.SlotFast
		}
		k := key{slot, m.Model}
		i, seen := index[k]
		if !seen {
			i = len(out)
			index[k] = i
			out = append(out, assistantModelRow{Slot: slot, Model: m.Model})
		}
		out[i].Answers += m.Answers
		out[i].UnitsIn += m.UnitsIn
		out[i].UnitsOut += m.UnitsOut
		micros[k] += m.CostMicros
	}
	// Sum in micro-dollars and convert once, so the dollars carry no float drift.
	for i := range out {
		out[i].CostUSD = dollars(micros[key{out[i].Slot, out[i].Model}])
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].CostUSD > out[b].CostUSD })
	return out
}

func personViews(people []store.AssistantPersonUsage) []assistantPersonRow {
	out := make([]assistantPersonRow, 0, len(people))
	for _, person := range people {
		out = append(out, assistantPersonRow{
			UserID: person.UserID, Name: person.Name, Email: person.Email, Groups: nonNilStrings(person.Groups),
			Answers: person.Answers, CostUSD: dollars(person.CostMicros), UnitsToday: person.UnitsToday,
			LimitHits: person.LimitHits, LastAt: person.LastAt,
		})
	}
	return out
}

func (s *server) getAssistantUsage(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	scope, ok := s.loadUsageScope(w, r)
	if !ok {
		return
	}
	view, err := s.buildUsageView(r.Context(), scope)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *server) buildUsageView(ctx context.Context, scope usageScope) (assistantUsageView, error) {
	db, p := s.Pool, scope.period
	today, err := dayStart(scope.now, scope.zone)
	if err != nil {
		return assistantUsageView{}, err
	}
	totals, err := store.AssistantUsageTotalsFor(ctx, db, p)
	if err != nil {
		return assistantUsageView{}, err
	}
	days, err := store.AssistantDailyUsage(ctx, db, p, nil)
	if err != nil {
		return assistantUsageView{}, err
	}
	tasks, err := store.AssistantUsageByTask(ctx, db, p, nil)
	if err != nil {
		return assistantUsageView{}, err
	}
	models, err := store.AssistantUsageByModel(ctx, db, p)
	if err != nil {
		return assistantUsageView{}, err
	}
	cards, err := store.AssistantCardUsageFor(ctx, db, p)
	if err != nil {
		return assistantUsageView{}, err
	}
	reads, err := store.AssistantReadsByRoute(ctx, db, p)
	if err != nil {
		return assistantUsageView{}, err
	}
	people, err := store.AssistantUsageByPerson(ctx, db, p, today)
	if err != nil {
		return assistantUsageView{}, err
	}
	groups, err := store.AssistantUsageByGroup(ctx, db, p)
	if err != nil {
		return assistantUsageView{}, err
	}
	granted, err := store.AssistantGrantedPeople(ctx, db)
	if err != nil {
		return assistantUsageView{}, err
	}

	costUSD := dollars(totals.CostMicros)
	view := assistantUsageView{
		Period:     scope.view,
		MonthlyCap: scope.settings.Budget.MonthlyUSD,
		DailyLimit: scope.settings.Budget.DailyUnits,
		Totals: assistantUsageTotalsView{
			Answers: totals.Answers, Finished: totals.Outcomes[store.OutcomeDone], CostUSD: costUSD,
			UnitsIn: totals.UnitsIn, UnitsOut: totals.UnitsOut, ActivePeople: totals.ActivePeople,
			GrantedPeople: granted, MedianSeconds: totals.MedianSeconds, P90Seconds: totals.P90Seconds, MaxUnitsAnswer: totals.MaxUnitsAnswer,
		},
		Outcomes: totals.Outcomes,
		Days:     dayViews(days),
		Tasks:    taskViews(tasks),
		Models:   modelViews(models),
		Cards:    make([]assistantCardRow, 0, len(cards)),
		People:   personViews(people),
		Groups:   make([]assistantGroupRow, 0, len(groups)),
	}
	if totals.Answers > 0 {
		view.Totals.CostPerAnswerUSD = costUSD / float64(totals.Answers)
		view.Totals.UnitsPerAnswer = (totals.UnitsIn + totals.UnitsOut) / totals.Answers
	}
	for _, card := range cards {
		view.Cards = append(view.Cards, assistantCardRow{Kind: card.Kind, Suggested: card.Suggested, Opened: card.Opened, Used: card.Used})
	}
	for _, group := range groups {
		view.Groups = append(view.Groups, assistantGroupRow{
			GroupID: group.GroupID, Name: group.Name, Members: group.Members, Active: group.Active,
			Answers: group.Answers, CostUSD: dollars(group.CostMicros), LimitHits: group.LimitHits, TopTask: group.TopTask,
		})
	}
	for _, read := range reads {
		view.Reads.Total += read.Count
		switch readCategory(read.Route) {
		case "logs":
			view.Reads.Logs += read.Count
		case "runs":
			view.Reads.Runs += read.Count
		case "definitions":
			view.Reads.Definitions += read.Count
		default:
			view.Reads.Other += read.Count
		}
	}

	if scope.view.Key == periodThisMonth {
		projected, err := projectedMonthUSD(costUSD, scope.now, scope.zone)
		if err != nil {
			return assistantUsageView{}, err
		}
		view.ProjectedUSD = &projected
	}
	alertInput, err := s.usageAlertInput(ctx, scope, view.ProjectedUSD)
	if err != nil {
		return assistantUsageView{}, err
	}
	view.Alerts = usageAlerts(alertInput)

	monthTasks := tasks
	if scope.view.Key != periodThisMonth {
		month, _, err := resolveUsagePeriod(periodThisMonth, scope.now, scope.zone)
		if err != nil {
			return assistantUsageView{}, err
		}
		if monthTasks, err = store.AssistantUsageByTask(ctx, db, month, nil); err != nil {
			return assistantUsageView{}, err
		}
	}
	if view.Estimate, err = buildAssistantEstimate(monthTasks, scope.now, scope.zone); err != nil {
		return assistantUsageView{}, err
	}
	return view, nil
}

// usageAlertInput gathers what usageAlerts needs: the period's errors per day
// and, from the last 7 local days whatever the period, who was refused the
// most. Outcome "budget" covers the daily and the monthly limit alike.
func (s *server) usageAlertInput(ctx context.Context, scope usageScope, projected *float64) (usageAlertInput, error) {
	errorDays, err := store.AssistantErrorsByDay(ctx, s.Pool, scope.period)
	if err != nil {
		return usageAlertInput{}, err
	}
	input := usageAlertInput{MonthlyCapUSD: scope.settings.Budget.MonthlyUSD, ProjectedUSD: projected}
	book, err := store.LoadAssistantPriceBook(ctx, s.Pool)
	if err != nil {
		return usageAlertInput{}, err
	}
	for _, slot := range []string{store.SlotFast, store.SlotDeep} {
		if !scope.settings.Enabled || scope.settings.SlotModel(slot) == "" {
			continue // nothing is booked, so a missing price is no alert
		}
		input.PriceSlots = append(input.PriceSlots, priceSlotState{
			Slot: slot, Model: scope.settings.SlotModel(slot), State: assistantprices.SlotState(book, scope.settings, slot, scope.now),
		})
	}
	for _, day := range errorDays {
		input.ErrorsByDay = append(input.ErrorsByDay, dayCount{Day: day.Day.Format(usageDayLayout), Count: day.Count})
	}
	week, _, err := resolveUsagePeriod(period7Days, scope.now, scope.zone)
	if err != nil {
		return usageAlertInput{}, err
	}
	today, err := dayStart(scope.now, scope.zone)
	if err != nil {
		return usageAlertInput{}, err
	}
	people, err := store.AssistantUsageByPerson(ctx, s.Pool, week, today)
	if err != nil {
		return usageAlertInput{}, err
	}
	for _, person := range people {
		if person.LimitHits > 0 {
			input.LimitHits7d = append(input.LimitHits7d, personCount{UserID: person.UserID, Name: person.Name, Count: person.LimitHits})
		}
	}
	return input, nil
}

func (s *server) getAssistantPersonUsage(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	id, ok := pathID(r)
	if !ok {
		invalid(w, "id must be a positive integer")
		return
	}
	scope, ok := s.loadUsageScope(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if _, err := store.UserByID(ctx, s.Pool, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			notFound(w, "person")
			return
		}
		s.internalError(w, r, err)
		return
	}
	view, err := s.subjectUsage(ctx, scope, []int64{id})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *server) getAssistantGroupUsage(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	id, ok := pathID(r)
	if !ok {
		invalid(w, "id must be a positive integer")
		return
	}
	scope, ok := s.loadUsageScope(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	memberIDs, err := store.AssistantGroupMemberIDs(ctx, s.Pool, id)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "group")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	// A nil list would mean "everyone" to the store; a group without members is nobody.
	if memberIDs == nil {
		memberIDs = []int64{}
	}
	view, err := s.subjectUsage(ctx, scope, memberIDs)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	today, err := dayStart(scope.now, scope.zone)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	people, err := store.AssistantUsageByPerson(ctx, s.Pool, scope.period, today)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	isMember := make(map[int64]bool, len(memberIDs))
	for _, member := range memberIDs {
		isMember[member] = true
	}
	var members []store.AssistantPersonUsage
	for _, person := range people {
		if isMember[person.UserID] {
			members = append(members, person)
		}
	}
	view.MemberCosts = personViews(members)
	writeJSON(w, http.StatusOK, view)
}

// subjectUsage is the days and tasks of the given (non-nil) people.
func (s *server) subjectUsage(ctx context.Context, scope usageScope, userIDs []int64) (assistantSubjectUsageView, error) {
	days, err := store.AssistantDailyUsage(ctx, s.Pool, scope.period, userIDs)
	if err != nil {
		return assistantSubjectUsageView{}, err
	}
	tasks, err := store.AssistantUsageByTask(ctx, s.Pool, scope.period, userIDs)
	if err != nil {
		return assistantSubjectUsageView{}, err
	}
	return assistantSubjectUsageView{Period: scope.view, Days: dayViews(days), Tasks: taskViews(tasks)}, nil
}

// activityQuery is the filter of the activity list and its CSV export.
type activityQuery struct {
	filter store.AssistantActivityFilter
	view   assistantUsagePeriod
}

// parseActivityQuery reads period, outcome, user, limit and before. It writes
// the error response itself and reports whether the handler may go on.
func (s *server) parseActivityQuery(w http.ResponseWriter, r *http.Request) (activityQuery, bool) {
	scope, ok := s.loadUsageScope(w, r)
	if !ok {
		return activityQuery{}, false
	}
	query := r.URL.Query()
	filter := store.AssistantActivityFilter{From: scope.period.From, To: scope.period.To, Limit: activityDefaultLimit}
	if outcome := query.Get("outcome"); outcome != "" {
		if !knownOutcome(outcome) {
			invalid(w, "outcome must be open, done, error, cancelled, budget or timeout")
			return activityQuery{}, false
		}
		filter.Outcome = outcome
	}
	if raw := query.Get("user"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			invalid(w, "user must be a positive integer")
			return activityQuery{}, false
		}
		filter.UserID = id
	}
	if raw := query.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 {
			invalid(w, "limit must be a positive integer")
			return activityQuery{}, false
		}
		filter.Limit = min(limit, activityMaxLimit)
	}
	if raw := query.Get("before"); raw != "" {
		at, id, ok := decodeActivityCursor(raw)
		if !ok {
			invalid(w, "before is not a cursor this API gave")
			return activityQuery{}, false
		}
		filter.Before, filter.BeforeID = &at, id
	}
	return activityQuery{filter: filter, view: scope.view}, true
}

func knownOutcome(outcome string) bool {
	switch outcome {
	case store.OutcomeOpen, store.OutcomeDone, store.OutcomeError, store.OutcomeCancelled, store.OutcomeBudget, store.OutcomeTimeout:
		return true
	}
	return false
}

// activityCursor names the row a page ends on: "<RFC3339Nano>|<uuid>", base64url.
func activityCursor(row store.AssistantActivityRow) string {
	text := row.StartedAt.UTC().Format(time.RFC3339Nano) + "|" + row.RequestID
	return base64.RawURLEncoding.EncodeToString([]byte(text))
}

// decodeActivityCursor checks everything the store would otherwise pass to
// Postgres: a bad id would come back as a raw database error.
func decodeActivityCursor(cursor string) (time.Time, string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", false
	}
	stamp, id, found := strings.Cut(string(raw), "|")
	if !found || !uuidPattern.MatchString(id) {
		return time.Time{}, "", false
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}, "", false
	}
	return at, strings.ToLower(id), true
}

// activityContextIDs reads the run and job the page was on from the request's
// context, as the chat handler stored it (run_id, job_id).
func activityContextIDs(raw json.RawMessage) (runID, jobID int64) {
	var page struct {
		RunID int64 `json:"run_id"`
		JobID int64 `json:"job_id"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return 0, 0
	}
	return page.RunID, page.JobID
}

func (s *server) getAssistantActivity(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	query, ok := s.parseActivityQuery(w, r)
	if !ok {
		return
	}
	rows, err := store.ListAssistantActivity(r.Context(), s.Pool, query.filter)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view := assistantActivityView{Items: make([]assistantActivityItem, 0, len(rows))}
	for _, row := range rows {
		runID, jobID := activityContextIDs(row.Context)
		view.Items = append(view.Items, assistantActivityItem{
			RequestID: row.RequestID, UserID: row.UserID, Name: row.Name, StartedAt: row.StartedAt, EndedAt: row.EndedAt,
			Task: row.Task, Provider: row.Provider, Model: row.Model, RunID: runID, JobID: jobID, Reads: row.Reads,
			Units: row.UnitsIn + row.UnitsOut, CostUSD: dollars(row.CostMicros), Outcome: row.Outcome, CardUsed: row.CardUsed,
		})
	}
	if len(rows) == query.filter.Limit {
		view.Next = activityCursor(rows[len(rows)-1])
	}
	writeJSON(w, http.StatusOK, view)
}

var activityCSVHeader = []string{
	"started_at", "person", "email", "task", "run_id", "job_id", "reads", "units_in", "units_out",
	"cost_usd", "seconds", "outcome", "card_used", "model", "feedback",
}

// csvText keeps a spreadsheet from running a name or an email as a formula.
func csvText(text string) string {
	if text != "" && strings.ContainsRune("=+-@\t\r", rune(text[0])) {
		return "'" + text
	}
	return text
}

func csvID(id int64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

func (s *server) getAssistantActivityCSV(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	query, ok := s.parseActivityQuery(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="assistant-activity-`+query.view.From+`-`+query.view.To+`.csv"`)
	err := writeActivityCSV(w, func(fn func(store.AssistantActivityRow) error) error {
		return store.EachAssistantActivity(ctx, s.Pool, query.filter, fn)
	})
	if err != nil {
		// The status line is gone; the marker line tells the reader the file is cut off.
		s.Log.Error("assistant activity export failed", "error", err.Error())
	}
}

// incompleteCSVMarker ends an export that stopped on an error after its first
// line was sent, so a reader can tell it from a complete file.
const incompleteCSVMarker = "# export incomplete\n"

// writeActivityCSV writes the header, then a record for every row each hands
// to its callback. When each fails it writes incompleteCSVMarker and returns
// the error.
func writeActivityCSV(w io.Writer, each func(func(store.AssistantActivityRow) error) error) error {
	out := csv.NewWriter(w)
	if err := out.Write(activityCSVHeader); err != nil {
		return err
	}
	err := each(func(row store.AssistantActivityRow) error {
		return out.Write(csvRecord(row))
	})
	out.Flush()
	if err == nil {
		err = out.Error()
	}
	if err != nil {
		_, _ = io.WriteString(w, incompleteCSVMarker)
	}
	return err
}

// csvFeedback names the rating of an answer; "" when it was not rated.
func csvFeedback(rating int) string {
	switch {
	case rating > 0:
		return "helpful"
	case rating < 0:
		return "not_helpful"
	}
	return ""
}

func csvRecord(row store.AssistantActivityRow) []string {
	runID, jobID := activityContextIDs(row.Context)
	seconds := ""
	if row.EndedAt != nil {
		seconds = strconv.FormatFloat(row.EndedAt.Sub(row.StartedAt).Seconds(), 'f', 3, 64)
	}
	return []string{
		row.StartedAt.UTC().Format(time.RFC3339), csvText(row.Name), csvText(row.Email), row.Task, csvID(runID), csvID(jobID),
		strconv.FormatInt(row.Reads, 10), strconv.FormatInt(row.UnitsIn, 10), strconv.FormatInt(row.UnitsOut, 10),
		strconv.FormatFloat(dollars(row.CostMicros), 'f', 6, 64), seconds, row.Outcome, row.CardUsed,
		row.Model, csvFeedback(row.Feedback),
	}
}
