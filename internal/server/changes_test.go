package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"testing"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
	"github.com/abjelosevic88/pocket-homelab-places/internal/store"
)

type feedAnswer struct {
	Cursor  string         `json:"cursor"`
	Reset   bool           `json:"reset"`
	Full    bool           `json:"full"`
	More    bool           `json:"more"`
	Meta    map[string]any `json:"meta"`
	Changes []struct {
		Kind   string          `json:"kind"`
		ID     string          `json:"id"`
		Op     string          `json:"op"`
		Record json.RawMessage `json:"record"`
	} `json:"changes"`
}

func (a *app) raw(auth, path string) (int, []byte) {
	a.t.Helper()
	req, _ := http.NewRequest("GET", a.url+path, nil)
	req.Header.Set("Authorization", "Bearer "+auth)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

func (a *app) feed(auth, query string) feedAnswer {
	a.t.Helper()
	code, b := a.raw(auth, core.ChangesPath+"?"+query)
	var out feedAnswer
	if code != 200 || json.Unmarshal(b, &out) != nil {
		a.t.Fatalf("feed %s: %d %s", query, code, b)
	}
	return out
}

func (a *app) since(auth, cursor string) feedAnswer {
	a.t.Helper()
	f := a.feed(auth, "since="+url.QueryEscape(cursor))
	if f.Reset || f.More {
		a.t.Fatalf("feed since %s: reset %v more %v", cursor, f.Reset, f.More)
	}
	return f
}

// exported is the export's places[] and visits[] by kind and id, and its
// top-level scalars.
func (a *app) exported(auth string) (map[string]map[string]any, map[string]any) {
	a.t.Helper()
	code, b := a.raw(auth, "/api/v1/export.json")
	var doc map[string]any
	if code != 200 || json.Unmarshal(b, &doc) != nil {
		a.t.Fatalf("export: %d %s", code, b)
	}
	out := map[string]map[string]any{"place": {}, "visit": {}}
	for kind, key := range map[string]string{"place": "places", "visit": "visits"} {
		for _, e := range doc[key].([]any) {
			out[kind][id(e.(map[string]any))] = e
		}
	}
	top := map[string]any{}
	for k, v := range doc {
		if _, list := v.([]any); !list {
			top[k] = v
		}
	}
	return out, top
}

// ops are the changes as "kind:id:op", sorted.
func ops(f feedAnswer) []string {
	out := []string{}
	for _, c := range f.Changes {
		out = append(out, c.Kind+":"+c.ID+":"+c.Op)
	}
	sort.Strings(out)
	return out
}

func sameOps(t *testing.T, what string, f feedAnswer, want ...string) {
	t.Helper()
	want = append([]string{}, want...)
	sort.Strings(want)
	if got := ops(f); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: changes %v, want %v", what, got, want)
	}
}

// asExported checks every upsert against the export's element, field by field.
func asExported(t *testing.T, what string, f feedAnswer, exp map[string]map[string]any) {
	t.Helper()
	for _, c := range f.Changes {
		if c.Op != "upsert" {
			if _, ok := exp[c.Kind][c.ID]; ok {
				t.Fatalf("%s: %s %s deleted but in the export", what, c.Kind, c.ID)
			}
			continue
		}
		var rec any
		if err := json.Unmarshal(c.Record, &rec); err != nil {
			t.Fatal(err)
		}
		if want, ok := exp[c.Kind][c.ID]; !ok || !reflect.DeepEqual(rec, want) {
			t.Fatalf("%s: %s %s is\n%s\nthe export has\n%v", what, c.Kind, c.ID, c.Record, want)
		}
	}
}

// changesData is alice's places (a café with a visit, a restaurant with a
// plan, a list), a museum visited on a trip and paid with a Money
// transaction, and a place with nothing more; bob has his own.
func changesData(t *testing.T, a *app) (alice, bob map[string]string) {
	t.Helper()
	alice = a.seed(a.alice)
	museum := a.ok(a.alice, "POST", "/api/v1/places", map[string]any{"name": "Muzej Sarajeva", "kind": "museum", "city": "Sarajevo", "country": "BA", "currency": "bam"})
	trip := a.ok(a.alice, "POST", "/api/v1/visits", map[string]any{"place_id": num(museum, "id"), "date": store.AddDays(store.Today(), -20), "time": "11:00",
		"minutes": 90, "spent": 2000, "currency": "BAM", "trip_id": 7, "trip_name": "Sarajevo weekend", "with_whom": "Ana", "money": false})["visit"].(map[string]any)
	tx := int64(4411)
	if err := a.st.SetVisitMoney(context.Background(), a.ids["Alice"], n(id(trip)), &tx, false); err != nil {
		t.Fatal(err)
	}
	bare := a.ok(a.alice, "POST", "/api/v1/places", map[string]any{"name": "Vijećnica", "kind": "sight"})
	alice["museum"], alice["trip"], alice["bare"] = id(museum), id(trip), id(bare)
	bob = a.seed(a.bob)
	return alice, bob
}

// The full listing is the export, element by element, for each person.
func TestChangesFullIsTheExport(t *testing.T) {
	a := newMoveApp(t)
	aliceIDs, bobIDs := changesData(t, a)
	for _, who := range []struct {
		name, tok string
		theirs    map[string]string
	}{{"alice", a.alice, bobIDs}, {"bob", a.bob, aliceIDs}} {
		exp, top := a.exported(who.tok)
		if len(exp["place"]) == 0 || len(exp["visit"]) == 0 {
			t.Fatalf("%s: an empty export %v", who.name, exp)
		}
		f := a.feed(who.tok, "full=1")
		if !f.Full || f.Reset || f.More || f.Cursor == "" {
			t.Fatalf("%s full: %+v", who.name, f)
		}
		// meta: the export's top-level scalars (exported_at is now)
		delete(top, "exported_at")
		if f.Meta["exported_at"] == "" || f.Meta["exported_at"] == nil {
			t.Fatalf("%s meta without exported_at: %v", who.name, f.Meta)
		}
		meta := map[string]any{}
		for k, v := range f.Meta {
			if k != "exported_at" {
				meta[k] = v
			}
		}
		if !reflect.DeepEqual(meta, top) {
			t.Fatalf("%s meta %v, the export %v", who.name, f.Meta, top)
		}
		// every element, nothing more, nothing less
		var want []string
		for kind, m := range exp {
			for i := range m {
				want = append(want, kind+":"+i+":upsert")
			}
		}
		sameOps(t, who.name+" full", f, want...)
		asExported(t, who.name+" full", f, exp)
		for k, kind := range map[string]string{"cafe": "place", "rest": "place", "visit": "visit", "plan": "visit"} {
			for _, c := range f.Changes {
				if c.Kind == kind && c.ID == who.theirs[k] {
					t.Fatalf("%s sees the other person's %s %s", who.name, c.Kind, c.ID)
				}
			}
		}
	}
	// the visit on a trip carries what Insights keeps, joined and computed
	exp, _ := a.exported(a.alice)
	v := exp["visit"][aliceIDs["trip"]].(map[string]any)
	if v["place_name"] != "Muzej Sarajeva" || v["place_kind"] != "museum" || v["city"] != "Sarajevo" || v["trip_name"] != "Sarajevo weekend" || num(v, "money_tx_id") != 4411 || v["planned"] != false {
		t.Fatalf("the trip visit: %v", v)
	}
	if p := exp["visit"][aliceIDs["plan"]].(map[string]any); p["planned"] != true {
		t.Fatalf("the plan: %v", p)
	}
}

// From a cursor: only what changed for the person, deletions included, each
// record as the export has it now.
func TestChangesSinceCursor(t *testing.T) {
	a := newMoveApp(t)
	ids, bob := changesData(t, a)
	ctx, uid := context.Background(), a.ids["Alice"]
	cur := a.feed(a.alice, "full=1").Cursor
	step := func(what string, want ...string) {
		t.Helper()
		f := a.since(a.alice, cur)
		sameOps(t, what, f, want...)
		exp, _ := a.exported(a.alice)
		asExported(t, what, f, exp)
		cur = f.Cursor
	}
	step("nothing changed")
	// a restart installs the journal again: the cursor still holds
	if err := changeFeed.Install(ctx, a.st.DB); err != nil {
		t.Fatal(err)
	}
	step("restarted")

	// a visit updated: the visit, and its place (rating, been)
	a.ok(a.alice, "PUT", "/api/v1/visits/"+ids["visit"], map[string]any{"rating": 3, "notes": "slow service"})
	step("visit updated", "visit:"+ids["visit"]+":upsert", "place:"+ids["cafe"]+":upsert")

	// a visit's Money link: the visit only (no field of its place changed)
	tx := int64(99)
	if err := a.st.SetVisitMoney(ctx, uid, n(ids["visit"]), &tx, true); err != nil {
		t.Fatal(err)
	}
	step("money linked", "visit:"+ids["visit"]+":upsert")

	// a place added
	added := id(a.ok(a.alice, "POST", "/api/v1/places", map[string]any{"name": "Zlatna ribica", "kind": "bar", "city": "Sarajevo"}))
	step("place added", "place:"+added+":upsert")

	// a visit added: the visit and its place (count, last visit, spent)
	nv := id(a.ok(a.alice, "POST", "/api/v1/visits", map[string]any{"place_id": n(added), "date": store.Today(), "spent": 1200, "money": false})["visit"].(map[string]any))
	step("visit added", "visit:"+nv+":upsert", "place:"+added+":upsert")

	// a place renamed: the place and every visit naming it
	a.ok(a.alice, "PUT", "/api/v1/places/"+ids["museum"], map[string]any{"name": "Muzej Sarajeva 1878–1918"})
	step("place renamed", "place:"+ids["museum"]+":upsert", "visit:"+ids["trip"]+":upsert")

	// a place's notes: no visit shows them, but saving a place writes every
	// column, and an update trigger OF name, kind, city fires on columns
	// written, changed or not: its visits are listed again, as they were
	a.ok(a.alice, "PUT", "/api/v1/places/"+ids["museum"], map[string]any{"notes": "closed on Mondays"})
	step("place notes", "place:"+ids["museum"]+":upsert", "visit:"+ids["trip"]+":upsert")
	// a place's rating alone (as a visit rated sets it): the place only
	if _, err := a.st.DB.Exec(`UPDATE places SET rating = 2 WHERE id = ?`, n(ids["museum"])); err != nil {
		t.Fatal(err)
	}
	step("place rating", "place:"+ids["museum"]+":upsert")

	// a visit deleted: gone, and its place changes
	a.ok(a.alice, "DELETE", "/api/v1/visits/"+nv, nil)
	step("visit deleted", "visit:"+nv+":delete", "place:"+added+":upsert")

	// a place deleted: it and its visits, as deletions
	a.ok(a.alice, "DELETE", "/api/v1/places/"+ids["rest"], nil)
	step("place deleted", "place:"+ids["rest"]+":delete", "visit:"+ids["plan"]+":delete")

	// a place put on a list, the list deleted: the place each time
	l := id(a.ok(a.alice, "POST", "/api/v1/lists", map[string]any{"name": "Rainy day", "place_ids": []int64{n(ids["bare"])}}))
	step("put on a list", "place:"+ids["bare"]+":upsert")
	a.ok(a.alice, "DELETE", "/api/v1/lists/"+l, nil)
	step("list deleted", "place:"+ids["bare"]+":upsert")

	// another person's changes are not alice's
	bobCur := a.feed(a.bob, "full=1").Cursor
	a.ok(a.bob, "PUT", "/api/v1/places/"+bob["cafe"], map[string]any{"name": "Bob's café"})
	a.ok(a.bob, "DELETE", "/api/v1/visits/"+bob["visit"], nil)
	step("bob's changes")
	f := a.since(a.bob, bobCur)
	sameOps(t, "bob's own feed", f, "place:"+bob["cafe"]+":upsert", "visit:"+bob["visit"]+":delete")

	// a cursor from nowhere: reset
	if f := a.feed(a.alice, "since=v1.nope.1.1"); !f.Reset || len(f.Changes) != 0 {
		t.Fatalf("a foreign cursor: %+v", f)
	}
	// and the full listing still matches the export after all that
	full := a.feed(a.alice, "full=1")
	exp, _ := a.exported(a.alice)
	asExported(t, "full after", full, exp)
	if len(full.Changes) != len(exp["place"])+len(exp["visit"]) {
		t.Fatalf("full after: %d changes, the export %d", len(full.Changes), len(exp["place"])+len(exp["visit"]))
	}
}

// The feed is part of the export: move:export reaches it, nothing else does.
func TestChangesLinkScope(t *testing.T) {
	a := newMoveApp(t)
	ids, _ := changesData(t, a)
	f := a.feed("pcx_alice_out", "full=1")
	if len(f.Changes) == 0 {
		t.Fatal("move:export: nothing listed")
	}
	// as alice: her café, not bob's (same name)
	cafes := []string{}
	for _, c := range f.Changes {
		var rec map[string]any
		_ = json.Unmarshal(c.Record, &rec)
		if c.Kind == "place" && rec["name"] == "Kafeterija" {
			cafes = append(cafes, c.ID)
		}
	}
	if !reflect.DeepEqual(cafes, []string{ids["cafe"]}) {
		t.Fatalf("move:export as alice lists the cafés %v, want %s", cafes, ids["cafe"])
	}
	if code, _ := a.raw("pcx_alice_in", core.ChangesPath+"?full=1"); code != 403 {
		t.Fatalf("move:import reads the feed: %d", code)
	}
	req := func(method, path string) *http.Request {
		r, _ := http.NewRequest(method, "http://x"+path, nil)
		return r
	}
	for _, c := range []struct {
		scope  string
		method string
		want   bool
	}{
		{core.ScopeMoveExport, "GET", true},
		{core.ScopeMoveExport, "POST", false},
		{core.ScopeMoveImport, "GET", false},
		{"places:read", "GET", false},
		{"places:write", "GET", false},
		{core.ScopeSearch, "GET", false},
		{core.ScopeDay, "GET", false},
		{core.ScopeWidget, "GET", false},
	} {
		if got := linkAllows([]string{c.scope}, req(c.method, core.ChangesPath)); got != c.want {
			t.Errorf("%s %s %s = %v, want %v", c.scope, c.method, core.ChangesPath, got, c.want)
		}
	}
}
