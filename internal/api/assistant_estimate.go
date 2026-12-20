package api

import (
	"math"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// assistantEstimateSlot is what one model slot is expected to cost this month.
type assistantEstimateSlot struct {
	Slot    string  `json:"slot"`
	Answers int64   `json:"answers"`
	USD     float64 `json:"usd"`
}

// assistantEstimate is the month's cost projected to its end at the pace so far, per model slot.
type assistantEstimate struct {
	TotalUSD float64                 `json:"total_usd"`
	Slots    []assistantEstimateSlot `json:"slots"`
}

// buildAssistantEstimate projects the answers and cost of the month's tasks so far to the end of the month.
// The cost is what the ledger booked, so it is at the prices of the day each answer was given. The digest and
// the palette use the fast model, like any task the slot table does not know.
func buildAssistantEstimate(tasks []store.AssistantTaskUsage, now time.Time, zone string) (assistantEstimate, error) {
	monthFirst, err := monthStart(now, zone)
	if err != nil {
		return assistantEstimate{}, err
	}
	elapsedDays := now.In(monthFirst.Location()).Day()
	factor := float64(monthFirst.AddDate(0, 1, -1).Day()) / float64(elapsedDays)

	var answers = map[string]int64{}
	var micros = map[string]int64{}
	for _, task := range tasks {
		slot, ok := assistantproxy.SlotFor(task.Task)
		if !ok {
			slot = assistantproxy.SlotFast
		}
		answers[slot] += task.Answers
		micros[slot] += task.CostMicros
	}
	estimate := assistantEstimate{}
	for _, slot := range []string{assistantproxy.SlotFast, assistantproxy.SlotDeep} {
		usd := math.Round(dollars(micros[slot])*factor*100) / 100
		estimate.Slots = append(estimate.Slots, assistantEstimateSlot{
			Slot: slot, Answers: int64(math.Round(float64(answers[slot]) * factor)), USD: usd,
		})
		estimate.TotalUSD += usd
	}
	estimate.TotalUSD = math.Round(estimate.TotalUSD*100) / 100
	return estimate, nil
}
