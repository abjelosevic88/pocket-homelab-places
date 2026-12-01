package server

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-places/internal/store"
)

// Only what changed (docs/changes.md in pocket-homelab-core): the export's
// places and visits that changed since a reader's cursor, deletions
// included, at GET /api/v1/pocket/changes under move:export. Pocket Insights
// reads it every night instead of the whole export.
//
// Each record is the element the export writes, from the same queries
// (exportPlaces, exportVisits), so every table a record is built from is a
// source here:
//   - a place: its own row; its visits (the visit count, last visit, next
//     plan and what was spent there); its list entries (the list ids).
//   - a visit: its own row; its place's name, kind and town. A place deleted
//     names its visits before they cascade away.
//
// Lists and list entries are not in the feed: the export carries them, the
// feed's readers do not ask for them.
var changeFeed = &core.ChangeFeed{Sources: []core.ChangeSource{
	{Kind: "place", Table: "places", ID: "{row}.id", Owner: "{row}.user_id"},
	{Kind: "place", Table: "visits", Columns: []string{"place_id", "date", "planned", "spent"},
		ID: "{row}.place_id", Owner: "(SELECT user_id FROM places WHERE id = {row}.place_id)"},
	{Kind: "place", Table: "list_places", Columns: []string{"list_id", "place_id"},
		ID: "{row}.place_id", Owner: "(SELECT user_id FROM places WHERE id = {row}.place_id)"},
	{Kind: "visit", Table: "visits", ID: "{row}.id", Owner: "{row}.user_id"},
	{Kind: "visit", Table: "places", Columns: []string{"name", "kind", "city"},
		Rows: "SELECT v.user_id AS owner, v.id AS id FROM visits v WHERE v.place_id = {row}.id"},
}}

// exportPlaces are the export's places[] (ids nil: all of them).
func (s *Server) exportPlaces(ctx context.Context, uid int64, ids []int64) ([]store.Place, error) {
	return s.store.ListPlaces(ctx, uid, store.PlaceFilter{IDs: ids})
}

// exportVisits are the export's visits[] (ids nil: all of them).
func (s *Server) exportVisits(ctx context.Context, uid int64, ids []int64) ([]store.Visit, error) {
	vs, _, err := s.store.ListVisits(ctx, uid, store.VisitFilter{Oldest: true, IDs: ids})
	return vs, err
}

// changesHandler serves the feed as the person the request acts for.
func (s *Server) changesHandler() http.HandlerFunc {
	return changeFeed.Handler(s.store.DB, core.ChangeReader{
		Owner: func(r *http.Request) (string, error) {
			uid := actorID(r.Context())
			if uid == 0 {
				return "", fmt.Errorf("changes: nobody signed in")
			}
			return strconv.FormatInt(uid, 10), nil
		},
		// the export's top-level facts (it has no schema_version)
		Meta: func(r *http.Request) (map[string]any, error) {
			return map[string]any{"app": "pocket-places", "version": Version, "exported_at": store.Now()}, nil
		},
		Load: s.feedLoad,
		IDs:  s.feedIDs,
	})
}

// feedLoad is the records of one kind among ids, as the export writes them.
func (s *Server) feedLoad(r *http.Request, kind string, ids []string) (map[string]any, error) {
	ctx, uid := r.Context(), actorID(r.Context())
	want := []int64{}
	for _, id := range ids {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
			want = append(want, n)
		}
	}
	out := map[string]any{}
	switch kind {
	case "place":
		ps, err := s.exportPlaces(ctx, uid, want)
		if err != nil {
			return nil, err
		}
		for _, p := range ps {
			out[strconv.FormatInt(p.ID, 10)] = p
		}
	case "visit":
		vs, err := s.exportVisits(ctx, uid, want)
		if err != nil {
			return nil, err
		}
		for _, v := range vs {
			out[strconv.FormatInt(v.ID, 10)] = v
		}
	default:
		return nil, fmt.Errorf("changes: no kind %q", kind)
	}
	return out, nil
}

// feedIDs is every id of one kind the export includes.
func (s *Server) feedIDs(r *http.Request, kind string) ([]string, error) {
	ctx, uid := r.Context(), actorID(r.Context())
	var ids []int64
	var err error
	switch kind {
	case "place":
		ids, err = s.store.PlaceIDs(ctx, uid)
	case "visit":
		ids, err = s.store.VisitIDs(ctx, uid)
	default:
		return nil, fmt.Errorf("changes: no kind %q", kind)
	}
	if err != nil {
		return nil, err
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = strconv.FormatInt(id, 10)
	}
	return out, nil
}
