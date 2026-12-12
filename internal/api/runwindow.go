package api

import (
	"context"
	"time"

	"github.com/rcss-labs/yumdrake/internal/changewindow"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// runChangeWindow is the change window status of the run at now, including a
// confirmed emergency start; nil for a restore. The engine says how the windows
// stand, as its gate sees them: own, foreign and tree environments. T5.
func (s *server) runChangeWindow(ctx context.Context, run store.Run, now time.Time) (*changeWindowStatusView, error) {
	if run.Kind == "restore" {
		return nil, nil
	}
	st, err := s.Runs.ChangeWindowStatus(ctx, s.Pool, run, now)
	if err != nil {
		return nil, err
	}
	view := &changeWindowStatusView{Governed: st.Governed, Open: st.Open, Windows: []changeWindowRef{}}
	for _, w := range st.Windows {
		view.Windows = append(view.Windows, changeWindowRef{ID: w.ID, Name: w.Name, Description: changewindow.Describe(w)})
	}
	switch {
	case st.Governed && !st.Open && st.EmergencyStartConfirmed:
		view.Open = true
		view.OpenByEmergencyStart = true
	case !st.Open && !st.NextOpensAt.IsZero():
		next := st.NextOpensAt.UTC()
		view.NextOpensAt = &next
	}
	return view, nil
}

// runEmergencyStart is the run's emergency start for the detail; nil when none. T5.
func (s *server) runEmergencyStart(ctx context.Context, runID int64) (*emergencyStartView, error) {
	emergency, found, err := store.GetEmergencyStart(ctx, s.Pool, runID)
	if err != nil || !found {
		return nil, err
	}
	names := map[int64]string{}
	requester, err := s.personName(ctx, names, emergency.RequestedBy)
	if err != nil {
		return nil, err
	}
	view := &emergencyStartView{
		Reason: emergency.Reason, RequestedByName: requester, RequestedAt: emergency.RequestedAt.UTC(),
	}
	if emergency.ConfirmedBy != nil {
		if view.ConfirmedByName, err = s.personName(ctx, names, *emergency.ConfirmedBy); err != nil {
			return nil, err
		}
	}
	if emergency.ConfirmedAt != nil {
		confirmed := emergency.ConfirmedAt.UTC()
		view.ConfirmedAt = &confirmed
	}
	return view, nil
}
