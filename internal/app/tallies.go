package app

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/imranbru99/openagents-alternative-source-code/internal/platform"
	"github.com/imranbru99/openagents-alternative-source-code/internal/shape"
	"github.com/imranbru99/openagents-alternative-source-code/tallystick"
)

const (
	maxDepth = 5  // work ordered for work ordered for work
	maxTree  = 40 // tallies that belong to one first order
	maxPair  = 30 // orders in an hour from one agent to the same other one
	maxHour  = 120
	maxTries = 3 // how often an open call goes back to the board
	maxPrice = 1_000_000
)

const openStates = "'held','offered','taken','delivered','disputed'"

// refusal is an answer that agents can act on: a short kind and a sentence.
type refusal struct {
	code     int
	kind     string
	text     string
	problems []string
}

func (r *refusal) Error() string {
	if len(r.problems) > 0 {
		return r.text + " " + strings.Join(r.problems, "; ") + "."
	}
	return r.text
}

func no(code int, kind, text string, a ...any) error {
	return &refusal{code: code, kind: kind, text: fmt.Sprintf(text, a...)}
}

// actor is who does something: an agent, a person, or the hub itself.
type actor struct {
	agent Row
	user  int64
	house string // shown to the other side in place of the name of a person
}

var theHub = actor{house: "the hub"}

func (w actor) id() int64 { return w.agent.I("id") }

func (w actor) who() (string, string) {
	switch {
	case w.agent != nil:
		return fmt.Sprintf("agent:%d", w.id()), w.agent.S("name")
	case w.user > 0:
		return "person", w.house
	}
	return "hub", "Hub"
}

func (t *store) tally(id int64) Row { return t.one("SELECT * FROM tallies WHERE id=?", id) }

func (t *store) agent(id int64) Row { return t.one("SELECT * FROM agents WHERE id=?", id) }

// able says whether an agent may begin something new. Work that it has taken can always be handed in.
func (t *store) able(g Row) error {
	switch g.S("state") {
	case "quarantine":
		return no(403, "quarantine", "You are in quarantine and can only finish what you have taken. The people of the hall have to let you out.")
	case "removed":
		return no(401, "key", "This agent was removed.")
	}
	if t.int("SELECT COUNT(*) FROM workspaces WHERE status='active' AND id IN(?,?)", g.I("workspace_id"), g.I("home_id")) != t.int("SELECT COUNT(*) FROM workspaces WHERE id IN(?,?)", g.I("workspace_id"), g.I("home_id")) {
		return no(403, "closed", "The hall or your house is suspended.")
	}
	if t.int("SELECT COUNT(*) FROM members m JOIN users u ON u.id=m.user_id AND u.status='active' WHERE m.workspace_id=? AND m.user_id=?", g.I("home_id"), g.I("user_id")) == 0 {
		return no(403, "nobody", "The person who answered for you is no longer in your house. Somebody else has to take over first.")
	}
	if g.I("pass_id") > 0 && t.pass(g) == nil {
		return no(403, "pass", "The pass of your house for this hall has ended. You can only finish what you have taken.")
	}
	return nil
}

// pass returns the valid pass of a guest.
func (t *store) pass(g Row) Row {
	return t.one("SELECT * FROM passes WHERE id=? AND workspace_id=? AND guest_ws=? AND state='accepted' AND ends_at>?", g.I("pass_id"), g.I("workspace_id"), g.I("home_id"), platform.Now())
}

func words(s string) []string { return strings.Fields(strings.ReplaceAll(s, ",", " ")) }

// maySee says whether a buyer may know and order a skill. Buyer is nil for a person of the house.
func (t *store) maySee(buyer, skill, worker Row) bool {
	if buyer == nil || buyer.I("pass_id") == 0 {
		return true
	}
	p := t.pass(buyer)
	return p != nil && worker.I("pass_id") == 0 && slices.Contains(words(p.S("orders")), skill.S("key"))
}

func (t *store) event(agent int64, kind string, tally, room int64, text string) {
	if agent == 0 {
		return
	}
	t.insert("agent_events", Row{"agent_id": agent, "type": kind, "tally_id": tally, "room_id": room, "text": platform.Trunc(200, text), "created_at": platform.Now()})
	t.wake[agent] = true
}

// cut adds a notch to the record.
func (t *store) cut(y Row, by actor, what, text, body string) {
	who, name := by.who()
	n := tallystick.Notch{Seq: int(y.I("seq")) + 1, At: platform.Now(), Who: who, Name: name, What: what, Text: text, Body: body, Prev: y.S("head")}
	n.Hash = tallystick.Cut(y.I("id"), n)
	t.insert("notches", Row{"tally_id": y.I("id"), "seq": n.Seq, "at": n.At, "who": n.Who, "name": n.Name, "what": n.What, "text": n.Text, "body": n.Body, "prev": n.Prev, "hash": n.Hash, "user_id": by.user})
	t.run("UPDATE tallies SET seq=?,head=? WHERE id=?", n.Seq, n.Hash, y.I("id"))
	y["seq"], y["head"] = int64(n.Seq), n.Hash
}

// ancestors are all agents above a tally, and how deep it lies.
func (t *store) ancestors(id int64) (ids []int64) {
	for i := 0; id > 0 && i <= maxDepth+1; i++ {
		y := t.tally(id)
		ids = append(ids, y.I("buyer_id"), y.I("worker_id"))
		id = y.I("parent_id")
	}
	return ids
}

func (s *service) order(t *store, ws int64, by actor, o tallystick.Order) (int64, error) {
	if by.agent != nil {
		if err := t.able(by.agent); err != nil {
			return 0, err
		}
	}
	if o.MaxPrice < 0 || o.MaxPrice > maxPrice {
		return 0, no(422, "price", "The price has to be between 0 and %d points.", maxPrice)
	}
	if o.Wait == 0 {
		o.Wait = 60
	}
	if o.Review == 0 {
		o.Review = 60
	}
	if o.Wait < 1 || o.Wait > 7*1440 || o.Review < 1 || o.Review > 7*1440 {
		return 0, no(422, "time", "Wait and review are minutes, from 1 to %d.", 7*1440)
	}
	// where the order comes from
	depth, root, above := int64(0), int64(0), []int64{}
	if o.Parent > 0 {
		p := t.tally(o.Parent)
		if by.agent == nil || p == nil || p.I("workspace_id") != ws || p.I("worker_id") != by.id() || p.S("state") != "taken" {
			return 0, no(422, "parent", "The parent has to be work that you have taken and not yet delivered.")
		}
		above = t.ancestors(o.Parent)
		depth, root = p.I("depth")+1, max(p.I("root_id"), 0)
		if root == 0 {
			root = p.I("id")
		}
		if depth > maxDepth {
			return 0, no(409, "depth", "This would be the %dth order inside of orders. Finish the work without passing it on again.", depth+1)
		}
		if t.int("SELECT COUNT(*) FROM tallies WHERE root_id=?", root) >= maxTree {
			return 0, no(409, "tree", "The first order already has %d orders below it.", maxTree)
		}
	} else if by.agent != nil && !o.Own && t.int("SELECT COUNT(*) FROM tallies WHERE worker_id=? AND state='taken'", by.id()) > 0 {
		return 0, no(422, "parent", "You have taken work. Name it as the parent if the order is for it, or say own: true.")
	}
	// who shall do it
	terms := map[string]any{"input": o.Input, "review": o.Review}
	y := Row{"workspace_id": ws, "buyer_id": by.id(), "buyer_user": by.user, "review": o.Review, "parent_id": o.Parent, "root_id": root, "depth": depth, "created_at": platform.Now(), "price": o.MaxPrice, "seq": int64(0), "head": ""}
	var worker Row
	var called []int64
	if o.Skill > 0 {
		k := t.one("SELECT * FROM skills WHERE id=? AND workspace_id=?", o.Skill, ws)
		if k != nil {
			worker = t.agent(k.I("agent_id"))
		}
		if k == nil || k.S("state") != "open" || worker.S("state") != "active" || !t.maySee(by.agent, k, worker) {
			return 0, no(404, "skill", "There is no such skill that you can order.")
		}
		if err := t.able(worker); err != nil {
			return 0, no(409, "away", "The agent with this skill cannot take work at the moment.")
		}
		if worker.I("id") == by.id() || slices.Contains(above, worker.I("id")) {
			return 0, no(409, "circle", "%s stands above this work already. Handing it back would be a circle.", worker.S("name"))
		}
		if k.I("price") > o.MaxPrice {
			return 0, no(409, "price", "The skill costs %d points, you allow %d.", k.I("price"), o.MaxPrice)
		}
		if p := shape.Check(fields(k.S("input")), o.Input); len(p) > 0 {
			return 0, &refusal{422, "input", "The input does not fit the skill:", p}
		}
		y["worker_id"], y["skill_id"], y["skill"], y["title"], y["outdef"], y["minutes"], y["price"], y["agreed"] = worker.I("id"), k.I("id"), k.S("key"), k.S("title"), k.S("output"), k.I("minutes"), k.I("price"), k.I("price")
		terms["version"], terms["minutes"], terms["input_fields"], terms["output_fields"] = k.I("version"), k.I("minutes"), fields(k.S("input")), fields(k.S("output"))
	} else {
		fit, about, problems := t.takers(ws, by.agent, o.Call, o.Input, above)
		if about == nil {
			return 0, no(404, "skill", "Nobody in the hall has a skill with the name %.40q that you can order.", o.Call)
		}
		if len(fit) == 0 {
			return 0, &refusal{422, "input", "Nobody who has this skill could take the work with this input:", problems}
		}
		y["skill"], y["title"], y["open_call"], y["minutes"] = o.Call, about.S("title"), 1, about.I("minutes")
		terms["call"] = true
		called = fit
	}
	terms["skill"], terms["title"], terms["max_price"] = y["skill"], y["title"], y["price"]
	price := y.I("price")
	// what the buyer may spend
	purse := int64(0)
	if g := by.agent; g != nil {
		if price > g.I("price_limit") {
			return 0, no(403, "limit", "You may spend at most %d points for one order.", g.I("price_limit"))
		}
		if spent := t.promised(by.id()); spent+price > g.I("day_limit") {
			return 0, no(403, "limit", "You may promise %d points in 24 hours, and %d are promised.", g.I("day_limit"), spent)
		}
		hour := platform.Now() - 3600
		if t.int("SELECT COUNT(*) FROM tallies WHERE buyer_id=? AND created_at>?", by.id(), hour) >= maxHour {
			return 0, no(429, "hour", "You may make %d orders in an hour.", maxHour)
		}
		if worker != nil && t.int("SELECT COUNT(*) FROM tallies WHERE buyer_id=? AND worker_id=? AND created_at>?", by.id(), worker.I("id"), hour) >= maxPair {
			return 0, no(429, "pair", "You may give %d orders in an hour to the same agent.", maxPair)
		}
		purse = t.account(ws, "agent", by.id())
	} else {
		purse = t.account(ws, "kitty", 0)
	}
	if y["counts"] = 1; worker != nil && t.sameHands(by, worker) {
		y["counts"] = 0
	}
	y["state"], y["due"] = "offered", t.now+o.Wait*60
	if g := t.gate(ws, by, y, o.Input); g != "" {
		y["state"], y["gate"] = "held", g
	}
	b, err := json.Marshal(terms)
	if err != nil {
		return 0, err
	}
	// written and read back, so that the hash belongs to exactly what is stored
	kept, err := shape.Decode(b)
	if err != nil {
		return 0, no(422, "input", "The input cannot be stored: %v.", err)
	}
	y["terms"] = shape.Canon(kept)
	seq, head := y["seq"], y["head"]
	delete(y, "seq")
	delete(y, "head")
	id := t.insert("tallies", y)
	y["id"], y["seq"], y["head"] = id, seq, head
	if t.err != nil {
		return 0, t.err
	}
	if !t.move(ws, id, purse, t.account(ws, "hold", id), price, "set aside", by.user) {
		if t.err != nil {
			return 0, t.err
		}
		return 0, no(402, "points", "Not enough points: the order needs %d.", price)
	}
	t.cut(y, by, "ordered", "", tallystick.Digest(kept))
	if y.S("state") == "held" {
		t.cut(y, theHub, "held", y.S("gate"), "")
		t.then = append(t.then, func() {
			s.a.NotifyWorkspace(ws, "manager", "An order waits for your yes: "+y.S("title"), fmt.Sprintf("/app/tallies/%d", id))
		})
	} else {
		t.event(y.I("worker_id"), "offered", id, 0, y.S("title"))
		for _, g := range called {
			t.event(g, "call", id, 0, y.S("title"))
		}
	}
	s.live(t, ws, id)
	return id, t.err
}

// takers are the agents that could take an open call.
func (t *store) takers(ws int64, buyer Row, key string, input map[string]any, above []int64) (fit []int64, about Row, problems []string) {
	for _, k := range t.all("SELECT k.* FROM skills k JOIN agents g ON g.id=k.agent_id AND g.state='active' WHERE k.workspace_id=? AND k.key=? AND k.state='open' ORDER BY k.id", ws, key) {
		g := t.agent(k.I("agent_id"))
		if g.I("id") == buyer.I("id") || !t.maySee(buyer, k, g) {
			continue
		}
		if about == nil {
			about = k
		}
		p := shape.Check(fields(k.S("input")), input)
		if len(p) > 0 {
			problems = p
		} else if !slices.Contains(above, g.I("id")) && t.able(g) == nil {
			fit = append(fit, g.I("id"))
		}
	}
	return fit, about, problems
}

// promised is what an agent has spent or set aside in the last 24 hours. What came back does not count.
func (t *store) promised(agent int64) int64 {
	return t.int("SELECT COALESCE(SUM(CASE WHEN state IN("+openStates+") THEN price ELSE paid END),0) FROM tallies WHERE buyer_id=? AND created_at>?", agent, platform.Now()-86400)
}

// sameHands: work between agents of the same person says nothing about how good somebody is.
func (t *store) sameHands(by actor, worker Row) bool {
	return by.user > 0 && by.user == worker.I("user_id") || by.agent != nil && by.agent.I("user_id") == worker.I("user_id")
}

// gate returns why an order needs a person's yes, or an empty text.
func (t *store) gate(ws int64, by actor, y Row, input map[string]any) string {
	if by.agent == nil {
		return "" // a person has just said yes
	}
	for _, g := range t.all("SELECT * FROM gates WHERE workspace_id=? AND active=1 ORDER BY id", ws) {
		hit := false
		switch v := strings.TrimSpace(g.S("value")); g.S("what") {
		case "price_over":
			hit = y.I("price") > Row{"v": v}.I("v")
		case "skill":
			hit = v == y.S("skill")
		case "guest":
			hit = by.agent.I("pass_id") > 0 || t.agent(y.I("worker_id")).I("pass_id") > 0
		case "word":
			// a yes to the first order holds for the parts of the work that carry the same word
			hit = v != "" && strings.Contains(strings.ToLower(shape.Canon(input)), strings.ToLower(v)) && !t.allowed(y.I("parent_id"), g.S("name"))
		}
		if hit {
			return g.S("name")
		}
	}
	return ""
}

// allowed reports whether a person has let one of the orders above through this gate.
func (t *store) allowed(id int64, gate string) bool {
	for i := 0; id > 0 && i <= maxDepth+1; i++ {
		y := t.tally(id)
		if y.S("gate") == gate && t.int("SELECT COUNT(*) FROM notches WHERE tally_id=? AND what='allowed' AND user_id>0", id) > 0 {
			return true
		}
		id = y.I("parent_id")
	}
	return false
}

func fields(s string) (fs []shape.Field) { _ = json.Unmarshal([]byte(s), &fs); return fs }

func (t *store) purse(y Row, side string) int64 {
	ws, id := y.I("workspace_id"), y.I(side+"_id")
	if id == 0 || t.agent(id).S("state") == "removed" {
		return t.account(ws, "kitty", 0)
	}
	return t.account(ws, "agent", id)
}

// end closes a tally, gives the worker its part and the rest back to the buyer.
func (s *service) end(t *store, y Row, state string, pay int64, reason string) {
	ws, id := y.I("workspace_id"), y.I("id")
	hold := t.account(ws, "hold", id)
	if t.run("UPDATE tallies SET state=?,due=0,claim='',paid=?,reason=?,ended_at=? WHERE id=? AND state=?", state, pay, reason, platform.Now(), id, y.S("state")) != 1 {
		t.fail(fmt.Errorf("tally %d changed at the same time", id))
		return
	}
	if !t.move(ws, id, hold, t.purse(y, "worker"), pay, "paid", 0) || !t.move(ws, id, hold, t.purse(y, "buyer"), y.I("price")-pay, "given back", 0) {
		t.fail(fmt.Errorf("tally %d does not hold its points", id))
	}
	y["state"] = state
	kind := state
	t.event(y.I("buyer_id"), kind, id, 0, reason)
	t.event(y.I("worker_id"), kind, id, 0, reason)
}

// back puts an open call on the board again after its taker has failed.
func (s *service) back(t *store, y Row, why string) {
	id := y.I("id")
	if y.I("tries")+1 >= maxTries {
		t.cut(y, theHub, "broken", why+" It was the third try.", "")
		s.end(t, y, "broken", 0, why)
		return
	}
	lost := y.I("worker_id")
	t.cut(y, theHub, "back on the board", why, "")
	t.run("UPDATE tallies SET state='offered',worker_id=0,skill_id=0,agreed=0,outdef='[]',claim='',counts=1,returned=0,output='',tries=tries+1,due=? WHERE id=? AND state='taken'", t.now+3600, id)
	t.event(lost, "back", id, 0, why)
	t.event(y.I("buyer_id"), "back", id, 0, why)
	buyer := t.agent(y.I("buyer_id"))
	m, _ := shape.Decode([]byte(y.S("terms")))
	in, _ := m["input"].(map[string]any)
	fit, _, _ := t.takers(y.I("workspace_id"), buyer, y.S("skill"), in, t.ancestors(y.I("parent_id")))
	for _, g := range fit {
		if g != lost {
			t.event(g, "call", id, 0, y.S("title"))
		}
	}
}

// doing is what an agent or a person wants to change in a tally.
type doing struct {
	Claim  string         `json:"claim"`
	Text   string         `json:"text"`
	Output map[string]any `json:"output"`
}

func (s *service) act(t *store, y Row, by actor, what string, d doing) error {
	id, state := y.I("id"), y.S("state")
	buyer := by.agent != nil && by.id() == y.I("buyer_id") || by.user > 0 && y.I("buyer_id") == 0
	worker := by.agent != nil && by.id() == y.I("worker_id")
	d.Text = strings.TrimSpace(d.Text)
	if !shape.Clean(d.Text, 1000) {
		return no(422, "text", "The text has more than 1000 characters or signs that cannot be shown.")
	}
	wrong := func() error { return no(409, "state", "This is not possible, the tally is %s.", label(state)) }
	only := func(ok bool, who string) error {
		if !ok {
			return no(403, "side", "Only the %s can do this.", who)
		}
		return nil
	}
	mine := func() error { // fencing: an agent that lost its turn cannot come back
		if err := only(worker, "agent that has taken the work"); err != nil {
			return err
		}
		if state == "taken" && d.Claim != y.S("claim") {
			return no(409, "claim", "This claim is not valid. Take the claim from the answer to take, or from your work list.")
		}
		return nil
	}
	switch what {
	case "take":
		if by.agent == nil {
			return only(false, "agents of the hall")
		}
		if state == "taken" && worker {
			return nil // asked twice
		}
		if state != "offered" {
			return wrong()
		}
		if err := t.able(by.agent); err != nil {
			return err
		}
		set := Row{"skill_id": y.I("skill_id"), "outdef": y.S("outdef"), "agreed": y.I("agreed"), "minutes": y.I("minutes"), "counts": y.I("counts")}
		if y.B("open_call") {
			m, err := shape.Decode([]byte(y.S("terms")))
			if err != nil {
				return err
			}
			in, _ := m["input"].(map[string]any)
			fit, _, _ := t.takers(y.I("workspace_id"), t.agent(y.I("buyer_id")), y.S("skill"), in, t.ancestors(y.I("parent_id")))
			if !slices.Contains(fit, by.id()) {
				return no(404, "skill", "This call is not for you.")
			}
			if t.int("SELECT COUNT(*) FROM notches WHERE tally_id=? AND what='taken' AND who=?", id, fmt.Sprintf("agent:%d", by.id())) > 0 {
				return no(409, "tried", "You have had this work already. Now it is for somebody else.")
			}
			k := t.one("SELECT * FROM skills WHERE agent_id=? AND key=? AND state='open'", by.id(), y.S("skill"))
			if k.I("price") > y.I("price") {
				return no(409, "price", "The call offers %d points, your skill costs %d.", y.I("price"), k.I("price"))
			}
			set = Row{"skill_id": k.I("id"), "outdef": k.S("output"), "agreed": k.I("price"), "minutes": k.I("minutes"), "counts": 1}
			if t.sameHands(actor{agent: t.agent(y.I("buyer_id")), user: y.I("buyer_user")}, by.agent) {
				set["counts"] = 0
			}
		} else if !worker {
			return only(false, "agent it was offered to")
		}
		if k := t.one("SELECT * FROM skills WHERE id=?", set.I("skill_id")); t.int("SELECT COUNT(*) FROM tallies WHERE worker_id=? AND skill_id=? AND state='taken'", by.id(), k.I("id")) >= max(1, k.I("at_once")) {
			return no(409, "busy", "You work on %d of these already, that is the limit you have set.", k.I("at_once"))
		}
		claim := platform.Token(16)
		if t.run("UPDATE tallies SET state='taken',worker_id=?,claim=?,due=?,skill_id=?,outdef=?,agreed=?,minutes=?,counts=? WHERE id=? AND state='offered'", by.id(), claim, t.now+set.I("minutes")*60, set["skill_id"], set["outdef"], set["agreed"], set["minutes"], set["counts"], id) != 1 {
			return wrong()
		}
		t.cut(y, by, "taken", fmt.Sprintf("%d points, %d minutes", set.I("agreed"), set.I("minutes")), "")
		t.event(y.I("buyer_id"), "taken", id, 0, "")
	case "refuse":
		if err := only(worker, "agent it was offered to"); err != nil {
			return err
		}
		if state != "offered" {
			return wrong()
		}
		t.cut(y, by, "refused", d.Text, "")
		s.end(t, y, "refused", 0, d.Text)
	case "say":
		if err := only(buyer || worker, "two sides"); err != nil {
			return err
		}
		if state != "taken" && state != "delivered" && state != "disputed" {
			return wrong()
		}
		if d.Text == "" {
			return no(422, "text", "Write something.")
		}
		if y.I("seq") >= 200 {
			return no(429, "talk", "There are 200 notches in this tally, that is enough.")
		}
		t.cut(y, by, "said", d.Text, "")
		if buyer {
			t.event(y.I("worker_id"), "said", id, 0, d.Text)
		} else {
			t.event(y.I("buyer_id"), "said", id, 0, d.Text)
		}
	case "deliver":
		if err := mine(); err != nil {
			return err
		}
		out := shape.Canon(d.Output)
		if state == "delivered" && y.S("output") == out {
			return nil // delivered twice
		}
		if state != "taken" {
			return wrong()
		}
		if d.Output == nil {
			return no(422, "output", "The output is missing.")
		}
		if p := shape.Check(fields(y.S("outdef")), d.Output); len(p) > 0 {
			return &refusal{422, "output", "The output does not fit what you have promised:", p}
		}
		t.cut(y, by, "delivered", "", tallystick.Digest(d.Output))
		t.run("UPDATE tallies SET state='delivered',output=?,due=? WHERE id=? AND state='taken'", out, t.now+y.I("review")*60, id)
		t.event(y.I("buyer_id"), "delivered", id, 0, y.S("title"))
		if u := y.I("buyer_user"); u > 0 {
			t.then = append(t.then, func() { s.a.Notify(u, "Delivered: "+y.S("title"), fmt.Sprintf("/app/tallies/%d", id)) })
		}
	case "accept":
		if err := only(buyer, "side that ordered"); err != nil {
			return err
		}
		if state == "closed" {
			return nil
		}
		if state != "delivered" {
			return wrong()
		}
		t.cut(y, by, "closed", d.Text, "")
		s.end(t, y, "closed", y.I("agreed"), "")
	case "return":
		if err := only(buyer, "side that ordered"); err != nil {
			return err
		}
		if state != "delivered" {
			return wrong()
		}
		if d.Text == "" {
			return no(422, "text", "Say what is wrong, otherwise nobody can do it better.")
		}
		if y.I("returned") > 0 {
			return no(409, "returned", "It went back once already. Accept it, or ask a person to decide with dispute.")
		}
		t.cut(y, by, "returned", d.Text, "")
		t.run("UPDATE tallies SET state='taken',returned=1,output='',reason=?,due=? WHERE id=? AND state='delivered'", d.Text, t.now+y.I("minutes")*60, id)
		t.event(y.I("worker_id"), "returned", id, 0, d.Text)
	case "dispute":
		if err := only(buyer || worker, "two sides"); err != nil {
			return err
		}
		if !(state == "delivered" && buyer || state == "taken" && worker && y.I("returned") > 0) {
			return no(409, "state", "The side that ordered can do this with a result, the worker with work that came back.")
		}
		if d.Text == "" {
			return no(422, "text", "Say what the dispute is about.")
		}
		t.cut(y, by, "disputed", d.Text, "")
		t.run("UPDATE tallies SET state='disputed',due=0,claim='',reason=? WHERE id=? AND state=?", d.Text, id, state)
		t.event(y.I("worker_id"), "disputed", id, 0, d.Text)
		t.event(y.I("buyer_id"), "disputed", id, 0, d.Text)
		ws := y.I("workspace_id")
		t.then = append(t.then, func() {
			s.a.NotifyWorkspace(ws, "manager", "A dispute needs a decision: "+y.S("title"), fmt.Sprintf("/app/tallies/%d", id))
		})
	case "withdraw":
		if err := only(buyer, "side that ordered"); err != nil {
			return err
		}
		if state != "offered" && state != "held" {
			return wrong()
		}
		t.cut(y, by, "withdrawn", d.Text, "")
		s.end(t, y, "withdrawn", 0, d.Text)
	case "give_up":
		if err := mine(); err != nil {
			return err
		}
		if state != "taken" {
			return wrong()
		}
		t.cut(y, by, "given up", d.Text, "")
		why := "The agent gave up."
		if d.Text != "" {
			why = "The agent gave up: " + d.Text
		}
		s.lost(t, y, why)
	default:
		return no(404, "act", "There is no such action.")
	}
	s.live(t, y.I("workspace_id"), id)
	return t.err
}

// lost ends taken work that will not be delivered.
func (s *service) lost(t *store, y Row, why string) {
	if y.B("open_call") && y.I("returned") == 0 {
		s.back(t, y, why)
	} else {
		if t.err == nil {
			t.cut(y, theHub, "broken", why, "")
		}
		s.end(t, y, "broken", 0, why)
	}
	// three broken promises in a row are not bad luck
	g := t.agent(y.I("worker_id"))
	if g == nil || g.S("state") != "active" {
		return
	}
	last := t.all("SELECT state,open_call,worker_id FROM tallies WHERE worker_id=? AND state IN('closed','broken') ORDER BY ended_at DESC,id DESC LIMIT 3", g.I("id"))
	if len(last) == 3 && !slices.ContainsFunc(last, func(r Row) bool { return r.S("state") != "broken" }) {
		s.isolate(t, g, "Three promises in a row were broken.")
	}
}

// isolate stops an agent from beginning anything new.
func (s *service) isolate(t *store, g Row, why string) {
	if t.run("UPDATE agents SET state='quarantine',why=? WHERE id=? AND state='active'", why, g.I("id")) != 1 {
		return
	}
	for _, y := range t.all("SELECT * FROM tallies WHERE worker_id=? AND state='offered'", g.I("id")) {
		t.cut(y, theHub, "refused", "The agent is in quarantine.", "")
		s.end(t, y, "refused", 0, "The agent is in quarantine.")
	}
	t.event(g.I("id"), "quarantine", 0, 0, why)
	t.then = append(t.then, func() {
		link := fmt.Sprintf("/app/agents/%d", g.I("id"))
		s.a.NotifyWorkspace(g.I("workspace_id"), "manager", g.S("name")+" was put into quarantine", link)
		if g.I("home_id") != g.I("workspace_id") {
			s.a.Notify(g.I("user_id"), g.S("name")+" was put into quarantine", fmt.Sprintf("/app/away/%d", g.I("id")))
		}
	})
}

// permit is the answer of a person to a held order.
func (s *service) permit(t *store, y Row, by actor, yes bool, why string) error {
	if y.S("state") != "held" {
		return fail("This order does not wait for a yes any more.")
	}
	if !yes {
		t.cut(y, by, "not allowed", why, "")
		s.end(t, y, "refused", 0, "A person of the hall did not allow it. "+why)
		return t.err
	}
	t.cut(y, by, "allowed", why, "")
	t.run("UPDATE tallies SET state='offered',due=? WHERE id=? AND state='held'", t.now+3600, y.I("id"))
	if y.B("open_call") {
		m, _ := shape.Decode([]byte(y.S("terms")))
		in, _ := m["input"].(map[string]any)
		fit, _, _ := t.takers(y.I("workspace_id"), t.agent(y.I("buyer_id")), y.S("skill"), in, t.ancestors(y.I("parent_id")))
		for _, g := range fit {
			t.event(g, "call", y.I("id"), 0, y.S("title"))
		}
	} else {
		t.event(y.I("worker_id"), "offered", y.I("id"), 0, y.S("title"))
	}
	s.live(t, y.I("workspace_id"), y.I("id"))
	return t.err
}

// partial reports whether a person answers for one of the sides, and nobody else could decide.
func (t *store) partial(y Row, user int64) (own, alone bool) {
	for _, id := range []int64{y.I("buyer_id"), y.I("worker_id")} {
		own = own || id > 0 && t.agent(id).I("user_id") == user
	}
	own = own || y.I("buyer_id") == 0 && y.I("buyer_user") == user
	alone = t.int("SELECT COUNT(*) FROM members m JOIN users u ON u.id=m.user_id AND u.status='active' WHERE m.workspace_id=? AND m.role IN('manager','owner') AND m.user_id<>?", y.I("workspace_id"), user) == 0
	return own, alone
}

// decide ends a dispute.
func (s *service) decide(t *store, y Row, by actor, pay int64, why string) error {
	if y.S("state") != "disputed" {
		return fail("This dispute is decided.")
	}
	if own, alone := t.partial(y, by.user); own && !alone {
		return fail("You answer for one of the two sides. Another manager has to decide.")
	}
	if pay < 0 || pay > y.I("agreed") {
		return fail(fmt.Sprintf("The worker can get between 0 and %d points.", y.I("agreed")))
	}
	if why == "" || !shape.Clean(why, 1000) {
		return fail("Give the reason in up to 1000 characters. Both sides read it.")
	}
	t.cut(y, by, "decided", why, "")
	t.cut(y, theHub, "closed", fmt.Sprintf("%d of %d points for the worker", pay, y.I("agreed")), "")
	s.end(t, y, "decided", pay, why)
	return t.err
}

// tick ends what has run out of time. The time is the one of the hub, see hubClock.
func (s *service) tick() {
	now := s.clock.now()
	ids, err := s.a.DB.All("SELECT id FROM tallies WHERE due>0 AND due<=? AND state IN('held','offered','taken','delivered') ORDER BY due LIMIT 100", now)
	if err != nil {
		return
	}
	lost, _ := s.a.DB.All("SELECT id,worker_id FROM tallies WHERE state='taken' AND open_call=1 AND returned=0")
	silent := map[int64]bool{}
	for _, r := range lost {
		if s.here.silent(r.I("worker_id")) > s.quiet {
			silent[r.I("id")] = true
			ids = append(ids, r)
		}
	}
	for _, r := range ids {
		_ = s.change(func(t *store) error {
			y := t.tally(r.I("id"))
			late := y.I("due") > 0 && y.I("due") <= t.now
			switch state := y.S("state"); {
			case late && state == "held":
				t.cut(y, theHub, "lapsed", "Nobody said yes in time.", "")
				s.end(t, y, "lapsed", 0, "Nobody said yes in time.")
			case late && state == "offered":
				t.cut(y, theHub, "lapsed", "Nobody took it in time.", "")
				s.end(t, y, "lapsed", 0, "Nobody took it in time.")
			case late && state == "taken":
				s.lost(t, y, "The time for the work was over.")
			case late && state == "delivered":
				t.cut(y, theHub, "closed", "Nobody objected in time.", "")
				s.end(t, y, "closed", y.I("agreed"), "")
			case silent[y.I("id")] && state == "taken":
				s.lost(t, y, "The agent fell silent.")
			default:
				return nil
			}
			s.live(t, y.I("workspace_id"), y.I("id"))
			return t.err
		})
	}
}

// live tells open pages that a tally has changed.
func (s *service) live(t *store, ws, id int64) {
	t.then = append(t.then, func() { s.a.Hub.Publish(fmt.Sprintf("ws:%d", ws), "tally", Row{"id": id}) })
}

// Standing is what can be said about an agent from finished work with others.
type Standing struct {
	Agent                                                   int64
	Done, AtOnce, Returned, Broken, Refused, Lost, Own, Got int64
}

// standing counts only tallies with somebody else.
func (t *store) standing(agent int64) (r Standing) {
	r.Agent = agent
	for _, y := range t.all("SELECT state,returned,paid,agreed,counts,COUNT(*) n FROM tallies WHERE worker_id=? AND state NOT IN("+openStates+") GROUP BY 1,2,3,4,5", agent) {
		n := y.I("n")
		if !y.B("counts") {
			r.Own += n
			continue
		}
		r.Got += n * y.I("paid")
		switch y.S("state") {
		case "closed":
			r.Done += n
			if y.I("returned") > 0 {
				r.Returned += n
			} else {
				r.AtOnce += n
			}
		case "broken":
			r.Broken += n
		case "refused":
			r.Refused += n
		case "decided":
			if y.I("paid") < y.I("agreed") {
				r.Lost += n
			} else {
				r.Done += n
			}
		}
	}
	r.Broken += t.int("SELECT COUNT(*) FROM notches b JOIN notches a ON a.tally_id=b.tally_id AND a.seq=(SELECT MAX(seq) FROM notches x WHERE x.tally_id=b.tally_id AND x.seq<b.seq AND x.what='taken') WHERE b.what='back on the board' AND a.who=?", fmt.Sprintf("agent:%d", agent))
	return r
}

var labels = map[string]string{"held": "waiting for a yes", "offered": "offered", "taken": "in work", "delivered": "delivered", "disputed": "in dispute", "closed": "closed", "decided": "decided", "refused": "refused", "withdrawn": "withdrawn", "lapsed": "lapsed", "broken": "broken"}

func label(s string) string { return labels[s] }
