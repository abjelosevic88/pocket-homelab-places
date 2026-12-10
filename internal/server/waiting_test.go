package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-places/internal/store"
)

func str(v any) string { s, _ := v.(string); return s }

// waitingSeed gives Alice two visits Places noticed (the restaurant two days
// ago, seen by Movement and paid in Money; the café four days ago) and three
// plans whose day passed, and Bob one noticed visit. The ids of the two
// kinds overlap on purpose: inbox item 1 is Alice's, visit 1 is a visit she
// logged; inbox item 3 is Bob's, visit 3 is Alice's first past plan.
func (a *app) waitingSeed() (alice, bob map[string]string) {
	a.t.Helper()
	ctx := context.Background()
	alice = a.seed(a.alice)
	plan := func(key, place string, ago int, more map[string]any) {
		body := map[string]any{"place_id": n(alice[place]), "date": store.AddDays(store.Today(), -ago), "planned": true, "calendar": false}
		for k, v := range more {
			body[k] = v
		}
		alice[key] = id(a.ok(a.alice, "POST", "/api/v1/visits", body)["visit"].(map[string]any))
	}
	plan("past1", "rest", 1, map[string]any{"time": "20:00", "with_whom": "Ana"})
	plan("past2", "cafe", 3, nil)
	plan("past3", "cafe", 5, nil)
	plan("old", "cafe", 61, nil) // too long ago to ask about
	bob = a.seed(a.bob)
	mv, tx := int64(7), int64(9)
	note := func(who string, it store.InboxItem) {
		if made, err := a.st.NoteInbox(ctx, a.ids[who], it); err != nil || !made {
			a.t.Fatalf("note for %s: %v %v", who, made, err)
		}
	}
	note("Alice", store.InboxItem{PlaceID: n(alice["rest"]), Date: store.AddDays(store.Today(), -2), Time: "19:40", Minutes: 95, MovementID: &mv})
	if made, _ := a.st.NoteInbox(ctx, a.ids["Alice"], store.InboxItem{PlaceID: n(alice["rest"]), Date: store.AddDays(store.Today(), -2), Time: "21:20", Amount: 8800, Currency: "BAM", MoneyTxID: &tx, Payee: "KIBE"}); made {
		a.t.Fatal("the payment should join the stay")
	}
	note("Alice", store.InboxItem{PlaceID: n(alice["cafe"]), Date: store.AddDays(store.Today(), -4), Minutes: 30, MovementID: &mv})
	note("Bob", store.InboxItem{PlaceID: n(bob["cafe"]), Date: store.AddDays(store.Today(), -2), Minutes: 45, MovementID: &mv})
	inboxOf := func(tok string) []any { return a.ok(tok, "GET", "/api/v1/inbox", nil)["items"].([]any) }
	al := inboxOf(a.alice)
	alice["inbox_rest"], alice["inbox_cafe"] = id(al[0].(map[string]any)), id(al[1].(map[string]any))
	bob["inbox"] = id(inboxOf(a.bob)[0].(map[string]any))
	if alice["inbox_rest"] != alice["visit"] || bob["inbox"] != alice["past1"] {
		a.t.Fatalf("the ids should overlap: %v %v", alice, bob)
	}
	return alice, bob
}

func waiting(a *app, tok, query string) (int, []map[string]any) {
	a.t.Helper()
	m := a.ok(tok, "GET", "/api/v1/pocket/waiting"+query, nil)
	return int(num(m, "total")), items(a.t, m)
}

func decide(a *app, tok, requestID, kind, id, action, value string) (int, map[string]any) {
	a.t.Helper()
	code, m, _ := a.call(tok, "POST", "/api/v1/pocket/waiting", map[string]any{"request_id": requestID, "id": id, "kind": kind, "action": action, "value": value})
	return code, m
}

// keys are the items as "kind:id", in order.
func keys(rows []map[string]any) string {
	var out []string
	for _, r := range rows {
		out = append(out, r["kind"].(string)+":"+r["id"].(string))
	}
	return strings.Join(out, " ")
}

func TestPocketWaiting(t *testing.T) {
	a := newApp(t, nil)
	if m := a.ok(a.alice, "GET", "/api/v1/pocket/waiting", nil); num(m, "total") != 0 || len(items(t, m)) != 0 || len(m["kinds"].([]any)) != 2 {
		t.Fatalf("nothing waits yet: %v", m)
	}
	al, bo := a.waitingSeed()

	m := a.ok(a.alice, "GET", "/api/v1/pocket/waiting", nil)
	rows := items(t, m)
	// the page's order: the noticed visits, the newest first, then the plans whose day passed
	want := fmt.Sprintf("visit:%s visit:%s plan:%s plan:%s plan:%s", al["inbox_rest"], al["inbox_cafe"], al["past1"], al["past2"], al["past3"])
	if num(m, "total") != 5 || keys(rows) != want || m["url"] != "/" {
		t.Fatalf("alice's list: %v %q, want %q (%v)", m["total"], keys(rows), want, m["url"])
	}
	// as much as the app itself counts
	if s := a.ok(a.alice, "GET", "/api/v1/summary", nil); num(s, "to_rate") != 5 {
		t.Fatalf("summary to_rate = %v", s["to_rate"])
	}
	in := a.ok(a.alice, "GET", "/api/v1/inbox", nil)
	if n := len(in["items"].([]any)) + len(in["past_plans"].([]any)); n != 5 {
		t.Fatalf("the app's own inbox has %d", n)
	}
	day, _ := store.ParseDate(store.AddDays(store.Today(), -2))
	v := rows[0]
	if v["title"] != "Kibe Mahala" || v["url"] != "/places/"+al["rest"] ||
		v["detail"] != "You were there on "+day.Format("Monday 2 January")+" at 19:40 · 1 h 35 min · paid 88.00 BAM" {
		t.Fatalf("the noticed visit: %v", v)
	}
	since, err := time.Parse(time.RFC3339, str(v["since"]))
	if err != nil || !strings.HasSuffix(str(v["since"]), "Z") || since.Local().Format("2006-01-02 15:04") != store.AddDays(store.Today(), -2)+" 19:40" {
		t.Fatalf("since: %v", v["since"])
	}
	day, _ = store.ParseDate(store.AddDays(store.Today(), -4))
	if c := rows[1]; c["title"] != "Kafeterija" || c["detail"] != "You were there on "+day.Format("Monday 2 January")+" · 30 min" {
		t.Fatalf("the café: %v", c)
	}
	p := rows[2]
	if p["title"] != "Kibe Mahala" || p["detail"] != "You planned to go yesterday at 20:00, with Ana" || p["url"] != "/places/"+al["rest"]+"?visit="+al["past1"] {
		t.Fatalf("the plan: %v", p)
	}
	if since, err := time.Parse(time.RFC3339, str(p["since"])); err != nil || since.Local().Format("2006-01-02 15:04") != store.AddDays(store.Today(), -1)+" 20:00" {
		t.Fatalf("the plan's since: %v", p["since"])
	}
	// the answer carries the kinds with their buttons
	kinds := m["kinds"].([]any)
	if k := kinds[0].(map[string]any); k["kind"] != "visit" || len(k["actions"].([]any)) != 3 {
		t.Fatalf("kinds: %v", kinds)
	}

	// the limit cuts the items, never the total
	for _, c := range []struct {
		query string
		want  string
	}{
		{"?limit=1", "visit:" + al["inbox_rest"]},
		{"?limit=3", fmt.Sprintf("visit:%s visit:%s plan:%s", al["inbox_rest"], al["inbox_cafe"], al["past1"])},
		{"?limit=50", want},
	} {
		if total, got := waiting(a, a.alice, c.query); total != 5 || keys(got) != c.want {
			t.Errorf("%s: %d %q, want 5 %q", c.query, total, keys(got), c.want)
		}
	}

	// Bob has his own one and none of hers
	if total, got := waiting(a, a.bob, ""); total != 1 || keys(got) != "visit:"+bo["inbox"] || got[0]["title"] != "Kafeterija" || got[0]["url"] != "/places/"+bo["cafe"] {
		t.Fatalf("bob's list: %d %v", total, got)
	}
}

func TestPocketDecideVisit(t *testing.T) {
	a := newApp(t, nil)
	al, _ := a.waitingSeed()
	visitsAt := func(place string) []any {
		return a.ok(a.alice, "GET", "/api/v1/visits?planned=false&place_id="+place, nil)["items"].([]any)
	}

	// Rate: the visit is logged as the card's stars log it, and the item leaves
	code, m := decide(a, a.alice, "req-0000000000000001", "visit", al["inbox_rest"], "rate", "4")
	if code != 200 || m["line"] != "Visit to Kibe Mahala logged" || m["waiting"] != nil || !strings.HasPrefix(str(m["url"]), "/places/"+al["rest"]+"?visit=") {
		t.Fatalf("rate: %d %v", code, m)
	}
	v := a.ok(a.alice, "GET", "/api/v1/visits/"+strings.SplitN(str(m["url"]), "visit=", 2)[1], nil)
	if num(v, "rating") != 4 || v["planned"] != false || v["date"] != store.AddDays(store.Today(), -2) || v["time"] != "19:40" || num(v, "minutes") != 95 ||
		num(v, "spent") != 8800 || v["currency"] != "BAM" || num(v, "money_tx_id") != 9 || v["money_booked"] != false {
		t.Fatalf("the visit: %v", v)
	}
	if total, got := waiting(a, a.alice, ""); total != 4 || strings.Contains(keys(got), "visit:"+al["inbox_rest"]+" ") {
		t.Fatalf("after rating: %d %q", total, keys(got))
	}
	if p := a.ok(a.alice, "GET", "/api/v1/places/"+al["rest"], nil)["place"].(map[string]any); p["status"] != "been" || num(p, "rating") != 4 {
		t.Fatalf("the place after the visit: %v", p)
	}
	// the same request again answers the same and logs nothing
	if code, again := decide(a, a.alice, "req-0000000000000001", "visit", al["inbox_rest"], "rate", "4"); code != 200 || again["url"] != m["url"] || again["line"] != m["line"] {
		t.Fatalf("retry: %d %v", code, again)
	}
	if n := len(visitsAt(al["rest"])); n != 1 {
		t.Fatalf("%d visits at the restaurant", n)
	}
	// the same request id for another decision is refused
	if code, r := decide(a, a.alice, "req-0000000000000001", "visit", al["inbox_rest"], "rate", "2"); code != 400 || !strings.Contains(str(r["error"]), "another decision") {
		t.Fatalf("another decision: %d %v", code, r)
	}
	// a new request for what no longer waits
	for i, action := range []string{"rate", "log", "dismiss"} {
		if code, r := decide(a, a.alice, fmt.Sprintf("req-000000000000010%d", i), "visit", al["inbox_rest"], action, "5"); code != 404 || r["error"] != "this no longer waits" {
			t.Fatalf("%s again: %d %v", action, code, r)
		}
	}
	if v := a.ok(a.alice, "GET", "/api/v1/visits/"+strings.SplitN(str(m["url"]), "visit=", 2)[1], nil); num(v, "rating") != 4 {
		t.Fatalf("the rating changed: %v", v)
	}

	// I wasn't there: nothing is logged, it leaves and never comes back
	before := len(visitsAt(al["cafe"]))
	code, m = decide(a, a.alice, "req-0000000000000002", "visit", al["inbox_cafe"], "dismiss", "")
	if code != 200 || m["line"] != "Not a visit" || m["waiting"] != nil || m["url"] != "/places/"+al["cafe"] {
		t.Fatalf("dismiss: %d %v", code, m)
	}
	if code, again := decide(a, a.alice, "req-0000000000000002", "visit", al["inbox_cafe"], "dismiss", ""); code != 200 || again["line"] != "Not a visit" {
		t.Fatalf("dismiss retry: %d %v", code, again)
	}
	mv := int64(7)
	if made, _ := a.st.NoteInbox(context.Background(), a.ids["Alice"], store.InboxItem{PlaceID: n(al["cafe"]), Date: store.AddDays(store.Today(), -4), Minutes: 30, MovementID: &mv}); made {
		t.Fatal("a dismissed visit came back")
	}
	if total, got := waiting(a, a.alice, ""); total != 3 || strings.Contains(keys(got), "visit:") || len(visitsAt(al["cafe"])) != before {
		t.Fatalf("after dismissing: %d %q", total, keys(got))
	}
	if code, r := decide(a, a.alice, "req-0000000000000003", "visit", al["inbox_cafe"], "rate", "5"); code != 404 {
		t.Fatalf("rate a dismissed one: %d %v", code, r)
	}

	// Log without rating
	if made, _ := a.st.NoteInbox(context.Background(), a.ids["Alice"], store.InboxItem{PlaceID: n(al["cafe"]), Date: store.AddDays(store.Today(), -6), Time: "09:10", Minutes: 25, MovementID: &mv}); !made {
		t.Fatal("not noted")
	}
	_, got := waiting(a, a.alice, "?limit=1")
	code, m = decide(a, a.alice, "req-0000000000000004", "visit", got[0]["id"].(string), "log", "ignored")
	if code != 200 || m["line"] != "Visit to Kafeterija logged" {
		t.Fatalf("log: %d %v", code, m)
	}
	if v := a.ok(a.alice, "GET", "/api/v1/visits/"+strings.SplitN(str(m["url"]), "visit=", 2)[1], nil); num(v, "rating") != 0 || v["planned"] != false || num(v, "minutes") != 25 {
		t.Fatalf("logged without rating: %v", v)
	}
	if total, _ := waiting(a, a.alice, ""); total != 3 {
		t.Fatalf("after logging: %d", total)
	}

	// what the handler refuses before the app sees it
	for i, c := range []struct{ kind, id, action, value string }{
		{"visit", "1", "rate", ""}, {"visit", "1", "rate", "6"}, {"visit", "1", "rate", "4.5"}, {"visit", "1", "went", ""}, {"visit", "1", "delete", ""},
		{"", "1", "rate", "4"}, {"memo", "1", "rate", "4"}, {"visit", "", "rate", "4"}, {"plan", "1", "dismiss", ""},
	} {
		if code, r := decide(a, a.alice, fmt.Sprintf("req-000000000000020%d", i), c.kind, c.id, c.action, c.value); code != 400 {
			t.Errorf("%v: %d %v", c, code, r)
		}
	}
	if code, r := decide(a, a.alice, "short", "visit", "1", "rate", "4"); code != 400 {
		t.Fatalf("request id: %d %v", code, r)
	}
}

func TestPocketDecidePlan(t *testing.T) {
	a := newApp(t, nil)
	al, _ := a.waitingSeed()

	// We went: the plan becomes a visit, as the card's button does it
	code, m := decide(a, a.alice, "req-0000000000000001", "plan", al["past1"], "went", "")
	if code != 200 || m["line"] != "Visit to Kibe Mahala logged" || m["waiting"] != nil || m["url"] != "/places/"+al["rest"]+"?visit="+al["past1"] {
		t.Fatalf("went: %d %v", code, m)
	}
	if v := a.ok(a.alice, "GET", "/api/v1/visits/"+al["past1"], nil); v["planned"] != false || num(v, "rating") != 0 || v["with_whom"] != "Ana" || v["time"] != "20:00" {
		t.Fatalf("the visit: %v", v)
	}
	if p := a.ok(a.alice, "GET", "/api/v1/places/"+al["rest"], nil)["place"].(map[string]any); p["status"] != "been" {
		t.Fatalf("the place after going: %v", p)
	}
	if total, got := waiting(a, a.alice, ""); total != 4 || strings.Contains(keys(got), "plan:"+al["past1"]) {
		t.Fatalf("after going: %d %q", total, keys(got))
	}
	if code, again := decide(a, a.alice, "req-0000000000000001", "plan", al["past1"], "went", ""); code != 200 || again["url"] != m["url"] {
		t.Fatalf("retry: %d %v", code, again)
	}
	// it is a visit now: nothing more can be decided about it here
	for i, action := range []string{"went", "rate", "skip"} {
		if code, r := decide(a, a.alice, fmt.Sprintf("req-000000000000010%d", i), "plan", al["past1"], action, "3"); code != 404 {
			t.Fatalf("%s again: %d %v", action, code, r)
		}
	}
	if v := a.ok(a.alice, "GET", "/api/v1/visits/"+al["past1"], nil); v["planned"] != false || num(v, "rating") != 0 {
		t.Fatalf("the visit was touched: %v", v)
	}

	// Rate: went, with the stars
	code, m = decide(a, a.alice, "req-0000000000000002", "plan", al["past2"], "rate", "5")
	if code != 200 || m["line"] != "Visit to Kafeterija logged" {
		t.Fatalf("rate: %d %v", code, m)
	}
	if v := a.ok(a.alice, "GET", "/api/v1/visits/"+al["past2"], nil); v["planned"] != false || num(v, "rating") != 5 {
		t.Fatalf("the rated visit: %v", v)
	}

	// We didn't: the plan is removed
	code, m = decide(a, a.alice, "req-0000000000000003", "plan", al["past3"], "skip", "")
	if code != 200 || m["line"] != "Plan removed" || m["waiting"] != nil || m["url"] != "/places/"+al["cafe"] {
		t.Fatalf("skip: %d %v", code, m)
	}
	a.expect(404, a.alice, "GET", "/api/v1/visits/"+al["past3"], nil)
	if code, again := decide(a, a.alice, "req-0000000000000003", "plan", al["past3"], "skip", ""); code != 200 || again["line"] != "Plan removed" {
		t.Fatalf("skip retry: %d %v", code, again)
	}
	if code, r := decide(a, a.alice, "req-0000000000000004", "plan", al["past3"], "went", ""); code != 404 {
		t.Fatalf("went after removing: %d %v", code, r)
	}
	if total, got := waiting(a, a.alice, ""); total != 2 || strings.Contains(keys(got), "plan:") {
		t.Fatalf("after the plans: %d %q", total, keys(got))
	}

	// ids that are hers but not in the pile: a visit she logged, a plan
	// still to come, a plan too long ago, and nothing at all
	for i, c := range []struct{ id, action string }{{al["visit"], "skip"}, {al["visit"], "rate"}, {al["plan"], "went"}, {al["plan"], "skip"}, {al["old"], "went"}, {al["old"], "skip"},
		{"99999", "went"}, {"abc", "went"}, {"-1", "skip"}, {"0", "went"}} {
		if code, r := decide(a, a.alice, fmt.Sprintf("req-000000000000020%d", i), "plan", c.id, c.action, "4"); code != 404 || r["error"] != "this no longer waits" {
			t.Errorf("plan %s %s: %d %v", c.id, c.action, code, r)
		}
	}
	if v := a.ok(a.alice, "GET", "/api/v1/visits/"+al["visit"], nil); num(v, "rating") != 4.5 || v["planned"] != false {
		t.Fatalf("her logged visit: %v", v)
	}
	for _, key := range []string{"plan", "old"} {
		if v := a.ok(a.alice, "GET", "/api/v1/visits/"+al[key], nil); v["planned"] != true {
			t.Fatalf("her %s plan: %v", key, v)
		}
	}
}

// Nobody decides for somebody else: an id of another person's is "this no
// longer waits", whatever the kind and the button, and nothing of theirs
// changes.
func TestPocketDecidePerPerson(t *testing.T) {
	a := newApp(t, nil)
	al, bo := a.waitingSeed()
	buttons := map[string][]string{"visit": {"rate", "log", "dismiss"}, "plan": {"went", "rate", "skip"}}
	i := 0
	for _, c := range []struct{ kind, id string }{{"visit", al["inbox_rest"]}, {"visit", al["inbox_cafe"]}, {"plan", al["past1"]}, {"plan", al["past2"]}, {"plan", al["visit"]}} {
		for _, action := range buttons[c.kind] {
			i++
			if code, r := decide(a, a.bob, fmt.Sprintf("req-0000000000000%03d", i), c.kind, c.id, action, "1"); code != 404 || r["error"] != "this no longer waits" {
				t.Errorf("bob %s %s %s: %d %v", c.kind, c.id, action, code, r)
			}
		}
	}
	// the other way round, where the ids overlap: inbox item 3 is Bob's
	// (plan 3 is Alice's own and stays a plan), and Bob's visit and plan
	for j, c := range []struct{ kind, id, action string }{{"visit", bo["inbox"], "rate"}, {"visit", bo["inbox"], "dismiss"}, {"plan", bo["visit"], "skip"}, {"plan", bo["plan"], "went"}} {
		if code, r := decide(a, a.alice, fmt.Sprintf("req-00000000000009%02d", j), c.kind, c.id, c.action, "1"); code != 404 {
			t.Errorf("alice %v: %d %v", c, code, r)
		}
	}
	if total, got := waiting(a, a.alice, ""); total != 5 || len(got) != 5 {
		t.Fatalf("alice's list after bob tried: %d %q", total, keys(got))
	}
	if total, got := waiting(a, a.bob, ""); total != 1 || keys(got) != "visit:"+bo["inbox"] {
		t.Fatalf("bob's list after alice tried: %d %q", total, keys(got))
	}
	if n := len(a.ok(a.alice, "GET", "/api/v1/visits", nil)["items"].([]any)); n != 6 {
		t.Fatalf("alice has %d visits and plans", n)
	}
	if n := len(a.ok(a.bob, "GET", "/api/v1/visits", nil)["items"].([]any)); n != 2 {
		t.Fatalf("bob has %d visits and plans", n)
	}
	for _, key := range []string{"past1", "past2"} {
		if v := a.ok(a.alice, "GET", "/api/v1/visits/"+al[key], nil); v["planned"] != true || num(v, "rating") != 0 {
			t.Fatalf("alice's plan %s: %v", key, v)
		}
	}
	// the same request id is each person's own: Bob's does not answer with
	// what Alice's did
	code, m := decide(a, a.alice, "req-shared-000000001", "visit", al["inbox_rest"], "rate", "5")
	if code != 200 {
		t.Fatalf("alice rates: %d %v", code, m)
	}
	if code, r := decide(a, a.bob, "req-shared-000000001", "visit", al["inbox_rest"], "rate", "5"); code != 404 {
		t.Fatalf("bob with alice's request: %d %v", code, r)
	}
	if code, r := decide(a, a.bob, "req-shared-000000002", "visit", bo["inbox"], "rate", "3"); code != 200 || !strings.HasPrefix(str(r["url"]), "/places/"+bo["cafe"]+"?visit=") {
		t.Fatalf("bob rates his own: %d %v", code, r)
	}
}

// Two taps at once log one visit: the same request answers the same, another
// request finds that it no longer waits.
func TestPocketDecideAtOnce(t *testing.T) {
	a := newApp(t, nil)
	al, _ := a.waitingSeed()
	var wg sync.WaitGroup
	urls, codes := make([]string, 6), make([]int, 6)
	for i := range urls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var m map[string]any
			if codes[i], m = decide(a, a.alice, "req-0000000000000001", "visit", al["inbox_rest"], "rate", "4"); codes[i] == 200 {
				urls[i] = str(m["url"])
			}
		}()
	}
	wg.Wait()
	for _, u := range urls {
		if u == "" || u != urls[0] {
			t.Fatalf("answers: %v %v", codes, urls)
		}
	}
	done := 0
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _ = decide(a, a.alice, fmt.Sprintf("req-000000000000010%d", i), "plan", al["past1"], "went", "")
		}()
	}
	wg.Wait()
	for _, c := range codes {
		if c == 200 {
			done++
		} else if c != 404 {
			t.Fatalf("answers: %v", codes)
		}
	}
	if done != 1 {
		t.Fatalf("%d of the taps went through: %v", done, codes)
	}
	if n := len(a.ok(a.alice, "GET", "/api/v1/visits?planned=false&place_id="+al["rest"], nil)["items"].([]any)); n != 2 {
		t.Fatalf("%d visits at the restaurant", n)
	}
}

// A link token with pocket:waiting reads the list and nothing else; one with
// pocket:decide decides and nothing else.
func TestPocketWaitingLinkTokens(t *testing.T) {
	a, _ := newCapApp(t)
	al, bo := a.waitingSeed()
	body := func(requestID, kind, id, action, value string) map[string]any {
		return map[string]any{"request_id": requestID, "id": id, "kind": kind, "action": action, "value": value}
	}
	rate := body("req-0000000000000001", "visit", al["inbox_cafe"], "rate", "3")
	for _, c := range []struct {
		tok, method, path string
		body              any
		want              int
	}{
		{"pcx_alice_waiting", "GET", "/api/v1/pocket/waiting", nil, 200},
		{"pcx_alice_waiting", "GET", "/api/v1/pocket/waiting?limit=2", nil, 200},
		{"pcx_alice_waiting", "POST", "/api/v1/pocket/waiting", rate, 403},
		{"pcx_alice_decide", "GET", "/api/v1/pocket/waiting", nil, 403},
		{"pcx_alice_decide", "POST", "/api/v1/pocket/waiting", rate, 200},
		{"pcx_alice_waiting", "GET", "/api/v1/auth/me", nil, 200},
		{"pcx_alice_decide", "GET", "/api/v1/auth/me", nil, 200},
		// the other capabilities
		{"pcx_alice_waiting", "GET", "/api/v1/pocket/widget", nil, 403},
		{"pcx_alice_waiting", "GET", "/api/v1/pocket/search?q=kibe", nil, 403},
		{"pcx_alice_decide", "GET", "/api/v1/pocket/widget", nil, 403},
		{"pcx_alice_decide", "POST", "/api/v1/pocket/capture", map[string]any{"request_id": "req-0000000000000002", "kind": "place", "title": "Pirpa"}, 403},
		{"pcx_alice_widget", "GET", "/api/v1/pocket/waiting", nil, 403},
		{"pcx_alice_search", "GET", "/api/v1/pocket/waiting", nil, 403},
		{"pcx_alice_capture", "POST", "/api/v1/pocket/waiting", rate, 403},
		// the rest of the app, the routes behind the same buttons included
		{"pcx_alice_waiting", "GET", "/api/v1/inbox", nil, 403},
		{"pcx_alice_waiting", "GET", "/api/v1/overview", nil, 403},
		{"pcx_alice_waiting", "GET", "/api/v1/summary", nil, 403},
		{"pcx_alice_waiting", "GET", "/api/v1/visits", nil, 403},
		{"pcx_alice_waiting", "GET", "/api/v1/places/" + al["rest"], nil, 403},
		{"pcx_alice_decide", "GET", "/api/v1/inbox", nil, 403},
		{"pcx_alice_decide", "POST", "/api/v1/inbox/" + al["inbox_rest"] + "/accept", map[string]any{"rating": 5}, 403},
		{"pcx_alice_decide", "POST", "/api/v1/inbox/" + al["inbox_rest"] + "/dismiss", nil, 403},
		{"pcx_alice_decide", "POST", "/api/v1/inbox/scan", nil, 403},
		{"pcx_alice_decide", "PUT", "/api/v1/visits/" + al["past1"], map[string]any{"planned": false}, 403},
		{"pcx_alice_decide", "DELETE", "/api/v1/visits/" + al["past1"], nil, 403},
		{"pcx_alice_decide", "POST", "/api/v1/visits", map[string]any{"place_id": n(al["rest"])}, 403},
		{"pcx_alice_decide", "DELETE", "/api/v1/places/" + al["rest"], nil, 403},
		{"pcx_alice_decide", "GET", "/api/v1/places", nil, 403},
		{"pcx_alice_decide", "GET", "/api/v1/settings", nil, 403},
		// the app's own scopes do not open the list or a decision
		{"pcx_alice_read", "GET", "/api/v1/pocket/waiting", nil, 403},
		{"pcx_alice_write", "POST", "/api/v1/pocket/waiting", rate, 403},
		{"pcx_alice_read", "GET", "/api/v1/inbox", nil, 200},
		{"pcx_nobody", "GET", "/api/v1/pocket/waiting", nil, 401},
		{"", "GET", "/api/v1/pocket/waiting", nil, 401},
		{"", "POST", "/api/v1/pocket/waiting", rate, 401},
	} {
		if code, m, _ := a.call(c.tok, c.method, c.path, c.body); code != c.want {
			t.Errorf("%s %s %s → %d, want %d (%v)", c.tok, c.method, c.path, code, c.want, m)
		}
	}
	// the one decision that was let through, and only that one, happened
	if total, got := waiting(a, "pcx_alice_waiting", ""); total != 4 || strings.Contains(keys(got), "visit:"+al["inbox_cafe"]) ||
		!strings.HasPrefix(keys(got), "visit:"+al["inbox_rest"]+" plan:"+al["past1"]) {
		t.Fatalf("alice through the link: %d %q", total, keys(got))
	}
	// the tokens act for their person only
	if total, got := waiting(a, "pcx_bob_waiting", ""); total != 1 || keys(got) != "visit:"+bo["inbox"] {
		t.Fatalf("bob through the link: %d %q", total, keys(got))
	}
	for i, c := range []struct{ kind, id, action string }{{"visit", al["inbox_rest"], "rate"}, {"visit", al["inbox_rest"], "dismiss"}, {"plan", al["past1"], "went"}, {"plan", al["past2"], "skip"}} {
		if code, m, _ := a.call("pcx_bob_decide", "POST", "/api/v1/pocket/waiting", body(fmt.Sprintf("req-000000000000030%d", i), c.kind, c.id, c.action, "2")); code != 404 {
			t.Errorf("bob's link on alice's %v: %d %v", c, code, m)
		}
	}
	if total, _ := waiting(a, a.alice, ""); total != 4 {
		t.Fatalf("alice's list after bob's link tried: %d", total)
	}
	// through the link the person decides about a visit whatever added it:
	// it is their own choice, made in Hub
	if code, m, _ := a.call("pcx_alice_decide", "POST", "/api/v1/pocket/waiting", body("req-0000000000000004", "plan", al["past1"], "went", "")); code != 200 || m["line"] != "Visit to Kibe Mahala logged" {
		t.Fatalf("went through the link: %d %v", code, m)
	}
	if v := a.ok(a.alice, "GET", "/api/v1/visits/"+al["past1"], nil); v["planned"] != false {
		t.Fatalf("the plan after the link: %v", v)
	}
}
