package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-places/internal/store"
)

// What waits for the person in Places, behind `capabilities.Waiting`
// (links.go): GET and POST /api/v1/pocket/waiting. It is the overview's "How
// was it?" and nothing else: the visits Places noticed in Pocket Movement and
// Pocket Money that are still open (kind visit, the id is the inbox item's),
// then the plans whose day has passed (kind plan, the id is the visit's), in
// the order of the page. The total is the summary's to_rate. A decision is
// one of the two cards' own buttons, done by the function the button's route
// calls.

const (
	waitVisit = "visit"
	waitPlan  = "plan"
)

// waitingList is what Places tells Core about the pile and its buttons.
var waitingList = &core.WaitingList{What: "Visits Places noticed that wait for your rating, and plans whose day has passed",
	Kinds: []core.WaitingKind{
		{Kind: waitVisit, One: "visit to rate", Many: "visits to rate", Actions: []core.WaitingAction{
			{Action: "rate", Label: "Rate", What: "Logs the visit with your rating, with the time, how long you stayed and what you paid", Style: "primary", Input: "rating"},
			{Action: "log", Label: "Log without rating", What: "Logs the visit and leaves the rating open"},
			{Action: "dismiss", Label: "I wasn't there", What: "Takes it off the list; Places does not ask about that place and day again"},
		}},
		{Kind: waitPlan, One: "plan whose day passed", Many: "plans whose day passed", Actions: []core.WaitingAction{
			{Action: "went", Label: "We went", What: "Turns the plan into a visit", Style: "primary"},
			{Action: "rate", Label: "Rate", What: "You went: turns the plan into a visit with your rating", Input: "rating"},
			{Action: "skip", Label: "We didn't", What: "Removes the plan, and its event from your calendar"},
		}},
	}}

// sinceUTC is a visit's day and time (the server's time zone, as they are
// kept) as RFC 3339 in UTC; a visit without a time counts from the day's start.
func sinceUTC(date, clock string) string {
	if clock == "" {
		clock = "00:00"
	}
	t, err := time.ParseInLocation("2006-01-02 15:04", date+" "+clock, time.Local)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// atText is " at 19:40", or nothing without a time.
func atText(clock string) string {
	if clock == "" {
		return ""
	}
	return " at " + clock
}

// waitingVisit is an open inbox item as its card says it: "You were there
// yesterday at 19:40 · 1 h 35 min · paid 88.00 BAM".
func waitingVisit(it *store.InboxItem) core.WaitingItem {
	var stayed, paid string
	if it.Minutes > 0 {
		stayed = durationText(it.Minutes)
	}
	if it.Amount > 0 {
		paid = "paid " + moneyText(it.Amount, it.Currency)
	}
	return core.WaitingItem{ID: itoa(it.ID), Kind: waitVisit, Title: it.PlaceName, Since: sinceUTC(it.Date, it.Time), URL: placeURL(it.PlaceID),
		Detail: dots("You were there "+pastDay(it.Date)+atText(it.Time), stayed, paid)}
}

// waitingPlan is a plan whose day passed as its card says it: "You planned
// to go yesterday at 19:30, with Ana".
func waitingPlan(v *store.Visit) core.WaitingItem {
	return core.WaitingItem{ID: itoa(v.ID), Kind: waitPlan, Title: v.PlaceName, Since: sinceUTC(v.Date, v.Time), URL: visitURL(v),
		Detail: "You planned to go " + pastDay(v.Date) + atText(v.Time) + commaThen(withText(v.WithWhom))}
}

// pocketWaiting is GET /pocket/waiting: the person's open inbox items, the
// newest first, then their plans whose day passed, the newest first.
func (s *Server) pocketWaiting(r *http.Request, limit int) (*core.WaitingData, error) {
	ctx := r.Context()
	uid := actorID(ctx)
	inbox, err := s.store.ListInbox(ctx, uid, store.InboxOpen, 0)
	if err != nil {
		return nil, err
	}
	past := s.pastPlans(ctx, uid)
	if len(inbox)+len(past) == 0 {
		return nil, nil
	}
	out := &core.WaitingData{Total: len(inbox) + len(past), URL: "/"}
	for i := range inbox {
		if len(out.Items) == limit {
			return out, nil
		}
		out.Items = append(out.Items, waitingVisit(&inbox[i]))
	}
	for i := range past {
		if len(out.Items) == limit {
			break
		}
		out.Items = append(out.Items, waitingPlan(&past[i]))
	}
	return out, nil
}

// decideLock is one person's lock: their decisions are taken one at a time.
func (s *Server) decideLock(uid int64) *sync.Mutex {
	mu, _ := s.decideMu.LoadOrStore(uid, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// pocketDecide is POST /pocket/waiting: one of a card's buttons for one item
// that is the person's own and still waits; anything else is ErrNotWaiting
// (another person's id reads as not found, as everywhere in the app). The
// answer is kept in the transaction that takes the item off the pile, so the
// same request_id again answers the same and does nothing; with another
// decision it answers 400. A decision that began is finished even when the
// caller hangs up, so asking again finds its answer.
func (s *Server) pocketDecide(r *http.Request, in core.DecideInput) (*core.DecideResult, error) {
	uid := actorID(r.Context())
	ctx := context.WithoutCancel(r.Context())
	id, err := strconv.ParseInt(in.ID, 10, 64)
	if err != nil || id <= 0 {
		return nil, core.ErrNotWaiting
	}
	op, err := core.NewOperation(fmt.Sprintf("places:user:%d:%s", uid, core.WaitingPath), in.RequestID, in)
	if err != nil {
		return nil, err
	}
	mu := s.decideLock(uid)
	mu.Lock()
	defer mu.Unlock()
	var res core.DecideResult
	found, err := op.Replay(ctx, s.store.DB, &res)
	switch {
	case errors.Is(err, core.ErrOperationConflict):
		return nil, fmt.Errorf("%w: this request was already used for another decision", core.ErrDecide)
	case err != nil:
		return nil, err
	case found:
		return &res, nil
	}
	keep := func(tx *sql.Tx) error { return op.Save(ctx, tx, res) }
	rating, _ := strconv.Atoi(in.Value) // 1 to 5 for "rate" (the SDK checked it), else 0: no rating

	switch in.Kind {
	case waitVisit:
		it, err := s.store.GetInbox(ctx, uid, id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && it.Status != store.InboxOpen) {
			return nil, core.ErrNotWaiting
		}
		if err != nil {
			return nil, err
		}
		if in.Action == "dismiss" {
			res = core.DecideResult{Line: "Not a visit", URL: placeURL(it.PlaceID)}
			err = s.store.SetInboxStatusThen(ctx, uid, it.ID, store.InboxDismissed, keep)
		} else {
			_, err = s.acceptInbox(ctx, uid, it, inboxAnswer{Rating: float64(rating)}, func(tx *sql.Tx, v *store.Visit) error {
				res = core.DecideResult{Line: "Visit to " + it.PlaceName + " logged", URL: placeURL(it.PlaceID)}
				if v.ID > 0 {
					res.URL = visitURL(v)
				}
				return keep(tx)
			})
		}
		if err != nil {
			return nil, notWaiting(err)
		}
	case waitPlan:
		v, err := s.store.GetVisit(ctx, uid, id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !isPastPlan(v)) {
			return nil, core.ErrNotWaiting
		}
		if err != nil {
			return nil, err
		}
		if in.Action == "skip" {
			res = core.DecideResult{Line: "Plan removed", URL: placeURL(v.PlaceID)}
			err = s.removeVisit(ctx, uid, v, keep)
		} else {
			before := *v
			stars := float64(rating)
			if msg := (visitInput{Planned: ptr(false), Rating: &stars}).apply(v, nil); msg != "" {
				return nil, fmt.Errorf("%w: %s", core.ErrDecide, msg)
			}
			res = core.DecideResult{Line: "Visit to " + v.PlaceName + " logged", URL: visitURL(v)}
			_, err = s.saveVisit(ctx, uid, v, before, keep)
		}
		if err != nil {
			return nil, notWaiting(err)
		}
	}
	return &res, nil
}

// notWaiting reads "gone meanwhile" as no longer waiting.
func notWaiting(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return core.ErrNotWaiting
	}
	return err
}
