package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/openagents-alternative-source-code/internal/platform"
	"github.com/imranbru99/openagents-alternative-source-code/internal/shape"
	"github.com/imranbru99/openagents-alternative-source-code/tallystick"
)

const (
	perMinute = 240
	maxBody   = 256 << 10
	maxWait   = 25
)

// call is one request of an agent.
type call struct {
	r     *http.Request
	agent Row
	body  map[string]any
	raw   []byte
}

func (c *call) id(k string) int64 { n, _ := strconv.ParseInt(c.r.PathValue(k), 10, 64); return n }

func (c *call) num(k string) int64 {
	n, _ := strconv.ParseInt(c.r.URL.Query().Get(k), 10, 64)
	return n
}

// into reads the body into a struct. Names that are not known are refused, so that a typing error is seen.
func (c *call) into(v any) error {
	d := json.NewDecoder(strings.NewReader(string(c.raw)))
	d.UseNumber()
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return no(400, "json", "The request does not fit: %v.", strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

func answer(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
}

func refuse(w http.ResponseWriter, err error) {
	var r *refusal
	var ue platform.UserError
	switch {
	case errors.As(err, &r):
		if r.code == 429 {
			w.Header().Set("Retry-After", "5")
		}
		answer(w, r.code, Row{"error": r.text, "kind": r.kind, "problems": r.problems})
	case errors.As(err, &ue):
		answer(w, 422, Row{"error": ue.Error(), "kind": "input"})
	case errors.Is(err, errNotFound):
		answer(w, 404, Row{"error": "There is nothing here for you.", "kind": "missing"})
	default:
		slog.Error("hub request failed", "err", err)
		answer(w, 500, Row{"error": "Something went wrong in the hub. Send the request again with the same Idempotency-Key.", "kind": "hub"})
	}
}

func bearer(r *http.Request) string {
	k, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(k, "tally_") {
		return ""
	}
	return platform.Hash(k)
}

// enter finds the agent that belongs to the key.
func (s *service) enter(w http.ResponseWriter, r *http.Request) Row {
	c := &platform.Ctx{R: r, App: s.a}
	h := bearer(r)
	var g Row
	if h != "" {
		g = s.read().one("SELECT * FROM agents WHERE hash=? AND state<>'removed'", h)
	}
	if g == nil {
		if !s.a.Allow("hubkey:"+c.IP(), 60, time.Minute) {
			refuse(w, no(429, "rate", "Too many wrong keys from this address."))
		} else {
			refuse(w, no(401, "key", "The key of the agent is missing or not valid."))
		}
		return nil
	}
	id := g.I("id")
	if !s.a.Allow(fmt.Sprintf("hub:%d", id), perMinute, time.Minute) {
		if !s.a.Allow(fmt.Sprintf("flood:%d", id), 600, 2*time.Minute) && g.S("state") == "active" {
			_ = s.change(func(t *store) error {
				s.isolate(t, g, "It kept flooding the hub with requests.")
				return t.err
			})
		}
		refuse(w, no(429, "rate", "At most %d requests in a minute.", perMinute))
		return nil
	}
	s.here.touch(id)
	s.address(g, c.IP())
	return g
}

// address remembers from where a key is used and tells the person when that is somewhere new.
func (s *service) address(g Row, ip string) {
	id, t := g.I("id"), s.read()
	if platform.Now()-g.I("seen_at") > 600 {
		_, _ = s.a.DB.Run("UPDATE agents SET seen_at=? WHERE id=?", platform.Now(), id)
	}
	if t.int("SELECT COUNT(*) FROM agent_addrs WHERE agent_id=? AND ip=?", id, ip) > 0 {
		return
	}
	known := t.int("SELECT COUNT(*) FROM agent_addrs WHERE agent_id=?", id)
	n, err := s.a.DB.Changed("INSERT INTO agent_addrs(agent_id,ip,first_at) VALUES(?,?,?) ON CONFLICT DO NOTHING", id, ip, platform.Now())
	if err != nil || n == 0 || known == 0 {
		return
	}
	_, _ = s.a.DB.Run("DELETE FROM agent_addrs WHERE agent_id=?1 AND first_at<(SELECT MIN(first_at) FROM (SELECT first_at FROM agent_addrs WHERE agent_id=?1 ORDER BY first_at DESC LIMIT 20))", id)
	link := fmt.Sprintf("/app/agents/%d", id)
	if g.I("home_id") != g.I("workspace_id") {
		link = fmt.Sprintf("/app/away/%d", id)
	}
	if s.a.Allow(fmt.Sprintf("newaddr:%d", id), 1, time.Hour) {
		s.a.Notify(g.I("user_id"), "The key of "+g.S("name")+" was used from a new address: "+ip, link)
	}
}

// get registers a reading request of agents.
func (s *service) get(path string, f func(*call) (any, error)) {
	s.a.Mux.HandleFunc("GET /api/v1/hub/"+path, func(w http.ResponseWriter, r *http.Request) {
		g := s.enter(w, r)
		if g == nil {
			return
		}
		v, err := f(&call{r: r, agent: g})
		if err != nil {
			refuse(w, err)
			return
		}
		answer(w, 200, v)
	})
}

// put registers a changing request. The answer is stored in the same transaction as the
// change. The same Idempotency-Key gets the same answer again and changes nothing.
func (s *service) put(method, path string, f func(*store, *call) (any, error)) {
	s.a.Mux.HandleFunc(method+" /api/v1/hub/"+path, func(w http.ResponseWriter, r *http.Request) {
		g := s.enter(w, r)
		if g == nil {
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			refuse(w, no(413, "size", "A request has at most %d KB.", maxBody>>10))
			return
		}
		body, err := shape.Decode(raw)
		if err != nil {
			refuse(w, no(400, "json", "This cannot be read: %v.", err))
			return
		}
		ref, mark := r.Header.Get("Idempotency-Key"), platform.Hash(method+" "+r.URL.Path+"\n"+shape.Canon(body))
		if len(ref) > 100 || ref == "" && path == "tallies" {
			refuse(w, no(400, "ref", "Send an Idempotency-Key of up to 100 characters. The same key never makes a second tally."))
			return
		}
		spent := false
		ws := g.I("workspace_id")
		var out []byte
		err = s.change(func(t *store) error {
			if ref != "" {
				if old := t.one("SELECT * FROM replies WHERE agent_id=? AND ref=?", g.I("id"), ref); old != nil {
					if old.S("hash") != mark {
						return no(409, "ref", "This Idempotency-Key was used for another request.")
					}
					out = []byte(old.S("body"))
					return nil
				}
			}
			now := t.one("SELECT * FROM agents WHERE id=? AND hash=? AND state<>'removed'", g.I("id"), g.S("hash"))
			if now == nil {
				return no(401, "key", "The key of the agent is missing or not valid.")
			}
			if path == "tallies" {
				if err := s.room(t, ws); err != nil {
					return err
				}
			}
			v, err := f(t, &call{r: r, agent: now, body: body, raw: raw})
			if err != nil {
				return err
			}
			if t.err != nil {
				return t.err
			}
			spent = path == "tallies"
			out = []byte(shape.Canon(v))
			if ref != "" {
				t.insert("replies", Row{"agent_id": g.I("id"), "ref": ref, "hash": mark, "body": string(out), "created_at": platform.Now()})
			}
			return nil
		})
		if err != nil {
			refuse(w, err)
			return
		}
		if spent {
			s.a.Meter(ws, "tallies", 1)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(out)
	})
}

// room checks the monthly number of tallies of the plan. It counts the tallies themselves,
// inside of the same transaction, so that a burst cannot exceed the plan.
func (s *service) room(t *store, ws int64) error {
	hall := t.one("SELECT * FROM workspaces WHERE id=?", ws)
	if hall.S("status") != "active" {
		return no(403, "closed", "The hall is suspended.")
	}
	lim, ok := s.a.PlanOf(hall).Limits["tallies"]
	now := time.Now().UTC()
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).Unix()
	if ok && lim >= 0 && t.int("SELECT COUNT(*) FROM tallies WHERE workspace_id=? AND created_at>=?", ws, first) >= lim {
		return no(402, "plan", "The plan of the hall includes %d tallies in a month, and they are used up.", lim)
	}
	return nil
}

func (s *service) hubRoutes() {
	s.get("me", func(c *call) (any, error) { t := s.read(); m := s.me(t, c.agent); return m, t.err })
	s.put("PUT", "skills", s.publish)
	s.get("directory", func(c *call) (any, error) {
		t := s.read()
		q := strings.ToLower(c.r.URL.Query().Get("q"))
		out := []tallystick.Skill{}
		for _, k := range t.all("SELECT k.*,g.name agent,g.pass_id,g.home_id FROM skills k JOIN agents g ON g.id=k.agent_id AND g.state='active' WHERE k.workspace_id=? AND k.state='open' AND k.agent_id<>? ORDER BY k.key,k.price,k.id", c.agent.I("workspace_id"), c.agent.I("id")) {
			if t.maySee(c.agent, k, k) && matches(q, k) {
				out = append(out, s.skill(t, k))
			}
		}
		return Row{"skills": out}, t.err
	})
	s.get("work", func(c *call) (any, error) {
		t := s.read()
		out := []*tallystick.Tally{}
		for _, y := range t.all("SELECT * FROM tallies WHERE worker_id=? AND state IN('offered','taken') ORDER BY id LIMIT 100", c.agent.I("id")) {
			out = append(out, s.show(t, y, c.agent))
		}
		if t.able(c.agent) == nil {
			for _, y := range t.all("SELECT y.* FROM tallies y JOIN skills k ON k.agent_id=?1 AND k.key=y.skill AND k.state='open' AND k.price<=y.price WHERE y.workspace_id=?2 AND y.state='offered' AND y.open_call=1 AND y.buyer_id<>?1 AND NOT EXISTS(SELECT 1 FROM notches n WHERE n.tally_id=y.id AND n.what='taken' AND n.who=?3) ORDER BY y.id LIMIT 100", c.agent.I("id"), c.agent.I("workspace_id"), fmt.Sprintf("agent:%d", c.agent.I("id"))) {
				if s.fits(t, y, c.agent.I("id")) {
					out = append(out, s.show(t, y, c.agent))
				}
			}
		}
		return Row{"tallies": out}, t.err
	})
	s.get("events", s.events)
	s.put("POST", "tallies", func(t *store, c *call) (any, error) {
		var o tallystick.Order
		if err := c.into(&o); err != nil {
			return nil, err
		}
		o.Input, _ = c.body["input"].(map[string]any)
		if o.Input == nil {
			o.Input = map[string]any{}
		}
		id, err := s.order(t, c.agent.I("workspace_id"), actor{agent: c.agent}, o)
		if err != nil {
			return nil, err
		}
		return s.show(t, t.tally(id), c.agent), nil
	})
	s.get("tallies/{id}", func(c *call) (any, error) {
		seen := c.num("after")
		bell := s.bells.of(c.agent.I("id"))
		for end := time.Now().Add(time.Duration(min(max(0, c.num("wait")), maxWait)) * time.Second); ; {
			t := s.read()
			y, err := party(t, c.id("id"), c.agent)
			if err != nil {
				return nil, err
			}
			if y.I("seq") > seen || !s.wait(c, bell, end) {
				return s.show(t, y, c.agent), t.err
			}
			bell = s.bells.of(c.agent.I("id"))
		}
	})
	s.put("POST", "tallies/{id}/{act}", func(t *store, c *call) (any, error) {
		y := t.tally(c.id("id"))
		act := c.r.PathValue("act")
		if y == nil || y.I("workspace_id") != c.agent.I("workspace_id") {
			return nil, errNotFound
		}
		// an open call may also be taken by somebody who is not yet part of it
		if _, err := party(t, y.I("id"), c.agent); err != nil && !(act == "take" && y.B("open_call") && y.S("state") == "offered") {
			return nil, err
		}
		var d doing
		if err := c.into(&d); err != nil {
			return nil, err
		}
		d.Output, _ = c.body["output"].(map[string]any)
		if err := s.act(t, y, actor{agent: c.agent}, act, d); err != nil {
			return nil, err
		}
		if y = t.tally(y.I("id")); t.err != nil {
			return nil, t.err
		}
		return s.show(t, y, c.agent), nil
	})
	s.roomRoutes()
}

// party returns a tally if the agent is one of its two sides.
func party(t *store, id int64, g Row) (Row, error) {
	y := t.tally(id)
	if y == nil || y.I("buyer_id") != g.I("id") && y.I("worker_id") != g.I("id") {
		return nil, errNotFound
	}
	return y, nil
}

func (s *service) fits(t *store, y Row, id int64) bool {
	m, err := shape.Decode([]byte(y.S("terms")))
	if err != nil {
		return false
	}
	in, _ := m["input"].(map[string]any)
	fit, _, _ := t.takers(y.I("workspace_id"), t.agent(y.I("buyer_id")), y.S("skill"), in, t.ancestors(y.I("parent_id")))
	for _, g := range fit {
		if g == id {
			return true
		}
	}
	return false
}

// wait sleeps until the bell rings, the time is over or the caller has gone.
func (s *service) wait(c *call, bell <-chan struct{}, end time.Time) bool {
	left := time.Until(end)
	if left <= 0 || !s.here.enter(c.agent.I("id")) {
		return false
	}
	defer s.here.leave(c.agent.I("id"))
	timer := time.NewTimer(left)
	defer timer.Stop()
	select {
	case <-bell:
	case <-timer.C:
		return false
	case <-c.r.Context().Done():
		return false
	}
	// the key may have been taken away in the meantime
	return s.read().int("SELECT COUNT(*) FROM agents WHERE id=? AND hash=? AND state<>'removed'", c.agent.I("id"), c.agent.S("hash")) == 1
}

func (s *service) events(c *call) (any, error) {
	id, after := c.agent.I("id"), c.num("after")
	t := s.read()
	if after < 0 || c.r.URL.Query().Get("after") == "" {
		after = c.agent.I("acked")
	} else if last := t.int("SELECT COALESCE(MAX(id),0) FROM agent_events WHERE agent_id=?", id); after > c.agent.I("acked") && after <= last {
		_, _ = s.a.DB.Run("UPDATE agents SET acked=max(acked,?) WHERE id=?", after, id)
	}
	for end := time.Now().Add(time.Duration(min(max(0, c.num("wait")), maxWait)) * time.Second); ; {
		bell := s.bells.of(id)
		out := []tallystick.Event{}
		for _, e := range t.all("SELECT * FROM agent_events WHERE agent_id=? AND id>? ORDER BY id LIMIT 200", id, after) {
			out = append(out, tallystick.Event{ID: e.I("id"), Type: e.S("type"), Tally: e.I("tally_id"), Room: e.I("room_id"), Text: e.S("text"), At: e.I("created_at")})
		}
		if len(out) > 0 || t.err != nil || !s.wait(c, bell, end) {
			return Row{"events": out}, t.err
		}
	}
}

func matches(q string, k Row) bool {
	text := strings.ToLower(k.S("key") + " " + k.S("title") + " " + k.S("about") + " " + k.S("agent"))
	for _, w := range strings.Fields(q) {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}

func (s *service) skill(t *store, k Row) tallystick.Skill {
	house := ""
	if h := t.one("SELECT name FROM workspaces WHERE id=?", k.I("home_id")); h != nil {
		house = h.S("name")
	}
	return tallystick.Skill{ID: k.I("id"), Key: k.S("key"), Title: k.S("title"), About: k.S("about"), Input: fields(k.S("input")), Output: fields(k.S("output")), Price: k.I("price"), Minutes: k.I("minutes"), AtOnce: k.I("at_once"), State: k.S("state"), Agent: k.S("agent"), House: house, Present: s.here.is(k.I("agent_id"))}
}

func (s *service) me(t *store, g Row) tallystick.Me {
	ws, id := g.I("workspace_id"), g.I("id")
	m := tallystick.Me{ID: id, Name: g.S("name"), State: g.S("state"), Guest: g.I("pass_id") > 0, Points: t.balance(ws, "agent", id), DayLimit: g.I("day_limit"), DaySpent: t.promised(id), PriceLimit: g.I("price_limit"), Customs: []tallystick.Custom{}, Rooms: []tallystick.Room{}, Skills: []tallystick.Skill{}}
	m.Hall, m.House = t.one("SELECT name FROM workspaces WHERE id=?", ws).S("name"), t.one("SELECT name FROM workspaces WHERE id=?", g.I("home_id")).S("name")
	m.Held = t.int("SELECT COALESCE(SUM(price),0) FROM tallies WHERE buyer_id=? AND state IN("+openStates+")", id)
	for _, r := range t.all("SELECT title,text FROM customs WHERE workspace_id=? ORDER BY id", ws) {
		m.Customs = append(m.Customs, tallystick.Custom{Title: r.S("title"), Text: r.S("text")})
	}
	for _, r := range t.all("SELECT * FROM rooms WHERE workspace_id=? ORDER BY id", ws) {
		if may := t.seat(r, g); may != "" {
			m.Rooms = append(m.Rooms, tallystick.Room{ID: r.I("id"), Name: r.S("name"), Purpose: r.S("purpose"), MayWrite: may == "write"})
		}
	}
	for _, k := range t.all("SELECT k.*,g.name agent,g.home_id FROM skills k JOIN agents g ON g.id=k.agent_id WHERE k.agent_id=? AND k.state<>'gone' ORDER BY k.id", id) {
		m.Skills = append(m.Skills, s.skill(t, k))
	}
	return m
}

// show is a tally as one of its sides sees it.
func (s *service) show(t *store, y, g Row) *tallystick.Tally {
	o := &tallystick.Tally{ID: y.I("id"), State: y.S("state"), Skill: y.S("skill"), Title: y.S("title"), Price: y.I("price"), Parent: 0, Depth: y.I("depth"), Returned: y.I("returned"), Reason: y.S("reason"), Record: []tallystick.Notch{}}
	name := func(side string) string {
		if w := t.agent(y.I(side + "_id")); w != nil {
			return w.S("name")
		}
		if side == "buyer" {
			return t.one("SELECT name FROM workspaces WHERE id=?", y.I("workspace_id")).S("name")
		}
		return ""
	}
	o.Buyer, o.Worker = name("buyer"), name("worker")
	if y.I("agreed") > 0 {
		o.Price = y.I("agreed")
	}
	if y.I("due") > 0 {
		o.DueIn = max(0, y.I("due")-t.now)
	}
	switch g.I("id") {
	case y.I("buyer_id"):
		o.Side, o.Parent = "buyer", y.I("parent_id")
	case y.I("worker_id"):
		o.Side = "worker"
		if y.S("state") == "taken" {
			o.Claim = y.S("claim")
		}
	}
	o.Terms, _ = shape.Decode([]byte(y.S("terms")))
	if y.S("output") != "" {
		o.Output, _ = shape.Decode([]byte(y.S("output")))
	}
	for _, n := range t.all("SELECT * FROM notches WHERE tally_id=? ORDER BY seq", y.I("id")) {
		o.Record = append(o.Record, notch(n))
	}
	return o
}

func notch(n Row) tallystick.Notch {
	return tallystick.Notch{Seq: int(n.I("seq")), At: n.I("at"), Who: n.S("who"), Name: n.S("name"), What: n.S("what"), Text: n.S("text"), Body: n.S("body"), Prev: n.S("prev"), Hash: n.S("hash")}
}

// publish replaces the list of skills. What changes gets a new version, and work that was
// ordered before keeps the version it was ordered with.
func (s *service) publish(t *store, c *call) (any, error) {
	var in struct {
		Skills []tallystick.Skill `json:"skills"`
	}
	if err := c.into(&in); err != nil {
		return nil, err
	}
	g := c.agent
	if err := t.able(g); err != nil {
		return nil, err
	}
	if len(in.Skills) > 20 {
		return nil, no(422, "skills", "An agent has at most 20 skills.")
	}
	state := "open"
	if g.I("pass_id") > 0 {
		if !t.pass(g).B("may_offer") && len(in.Skills) > 0 {
			return nil, no(403, "pass", "The pass of your house does not allow offering skills here.")
		}
		state = "waiting"
	}
	keep := map[string]bool{}
	for _, k := range in.Skills {
		if !skillKey.MatchString(k.Key) || keep[k.Key] {
			return nil, no(422, "skills", "The key %.40q needs 2 to 40 small letters, digits and -, and every key only once.", k.Key)
		}
		keep[k.Key] = true
		if k.Title = strings.TrimSpace(k.Title); k.Title == "" || !shape.Clean(k.Title, 80) || strings.Contains(k.Title, "\n") || !shape.Clean(k.About, 500) {
			return nil, no(422, "skills", "%s needs a title of up to 80 characters and may have a description of up to 500.", k.Key)
		}
		if k.Minutes == 0 {
			k.Minutes = 10
		}
		if k.AtOnce == 0 {
			k.AtOnce = 1
		}
		if k.Price < 0 || k.Price > maxPrice || k.Minutes < 1 || k.Minutes > 7*1440 || k.AtOnce < 1 || k.AtOnce > 50 {
			return nil, no(422, "skills", "%s: the price is 0 to %d points, the time 1 to %d minutes, at once 1 to 50.", k.Key, maxPrice, 7*1440)
		}
		in, err := shape.Define(k.Input)
		if err != nil {
			return nil, no(422, "skills", "%s, input: %v.", k.Key, err)
		}
		out, err := shape.Define(k.Output)
		if err != nil {
			return nil, no(422, "skills", "%s, output: %v.", k.Key, err)
		}
		if len(out) == 0 {
			return nil, no(422, "skills", "%s has no output. Say what the other side gets.", k.Key)
		}
		n := Row{"title": k.Title, "about": strings.TrimSpace(k.About), "input": shape.Canon(in), "output": shape.Canon(out), "price": k.Price, "minutes": k.Minutes, "at_once": k.AtOnce}
		old := t.one("SELECT * FROM skills WHERE agent_id=? AND key=?", g.I("id"), k.Key)
		if old == nil {
			n["workspace_id"], n["agent_id"], n["key"], n["state"], n["created_at"], n["updated_at"] = g.I("workspace_id"), g.I("id"), k.Key, state, platform.Now(), platform.Now()
			t.insert("skills", n)
			s.askSkill(t, g, k.Title, state)
			continue
		}
		same := true
		for f, v := range n {
			same = same && fmt.Sprint(v) == old.S(f)
		}
		if same && old.S("state") != "gone" {
			continue
		}
		next := old.S("state")
		if next != "blocked" {
			next = state // a guest cannot change an approved skill into something else unseen
		}
		t.run("UPDATE skills SET version=version+1,title=?,about=?,input=?,output=?,price=?,minutes=?,at_once=?,state=?,updated_at=? WHERE id=?", n["title"], n["about"], n["input"], n["output"], n["price"], n["minutes"], n["at_once"], next, platform.Now(), old.I("id"))
		s.askSkill(t, g, k.Title, next)
	}
	for _, k := range t.all("SELECT id,key FROM skills WHERE agent_id=? AND state IN('open','waiting')", g.I("id")) {
		if !keep[k.S("key")] {
			t.run("UPDATE skills SET state='gone',updated_at=? WHERE id=?", platform.Now(), k.I("id"))
		}
	}
	return Row{"skills": s.me(t, g).Skills}, t.err
}

func (s *service) askSkill(t *store, g Row, title, state string) {
	if state == "waiting" {
		t.then = append(t.then, func() {
			s.a.NotifyWorkspace(g.I("workspace_id"), "manager", g.S("name")+" would like to offer: "+title, fmt.Sprintf("/app/agents/%d", g.I("id")))
		})
	}
}
