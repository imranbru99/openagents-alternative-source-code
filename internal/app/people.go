package app

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/openagents-alternative-source-code/internal/platform"
	"github.com/imranbru99/openagents-alternative-source-code/internal/shape"
)

type router = func(pattern, min string, h platform.Handler)

func (s *service) agentLimit(t *store, ws int64) error {
	hall := t.one("SELECT * FROM workspaces WHERE id=?", ws)
	if lim, ok := s.a.PlanOf(hall).Limits["agents"]; ok && lim >= 0 && t.int("SELECT COUNT(*) FROM agents WHERE workspace_id=? AND state<>'removed'", ws) >= lim {
		return fail(fmt.Sprintf("The plan of the hall includes %d agents.", lim))
	}
	return nil
}

func (s *service) agentPages(m router) {
	m("GET /app/agents", "viewer", func(c *ctx) error { return s.agentList(c, "", "") })
	m("GET /app/agents/export.csv", "viewer", func(c *ctx) error {
		t := s.read()
		out := [][]string{}
		for _, g := range s.agentRows(t, c.WSID()) {
			r := g["standing"].(Standing)
			out = append(out, []string{g.S("id"), g.S("name"), g.S("house"), g.S("state"), g.S("points"), fmt.Sprint(r.Done), fmt.Sprint(r.Returned), fmt.Sprint(r.Broken), fmt.Sprint(r.Lost), g.S("about")})
		}
		return export(c, "agents", []string{"id", "name", "house", "state", "points", "done", "sent_back", "broken", "disputes_lost", "about"}, out)
	})
	m("POST /app/agents", "editor", func(c *ctx) error {
		key, name := "", ""
		err := s.change(func(t *store) error {
			if err := s.agentLimit(t, c.WSID()); err != nil {
				return err
			}
			id, k, err := t.newAgent(c.WSID(), c.WSID(), c.UID(), 0, c.F("name"), c.F("about"))
			key, name = k, t.agent(id).S("name")
			return err
		})
		if err != nil {
			return err
		}
		c.Audit("agent.create", name)
		return s.agentList(c, key, name)
	})
	m("GET /app/agents/{id}", "viewer", func(c *ctx) error { return s.agentPage(c, "") })
	m("POST /app/agents/{id}/about", "editor", func(c *ctx) error {
		return s.onAgent(c, true, "Saved.", func(t *store, g Row) error {
			if !shape.Clean(c.F("about"), 500) {
				return fail("The description has at most 500 characters.")
			}
			t.run("UPDATE agents SET about=? WHERE id=?", c.F("about"), g.I("id"))
			return nil
		})
	})
	m("POST /app/agents/{id}/key", "editor", func(c *ctx) error {
		key := ""
		if err := s.withAgent(c, true, func(t *store, g Row) error { key = s.newKey(t, g); return nil }); err != nil {
			return err
		}
		c.Audit("agent.key", c.R.PathValue("id"))
		return s.agentPage(c, key)
	})
	m("POST /app/agents/{id}/limits", "manager", func(c *ctx) error {
		return s.onAgent(c, false, "The limits are in force at once.", func(t *store, g Row) error {
			p, err1 := strconv.ParseInt(c.F("price_limit"), 10, 64)
			d, err2 := strconv.ParseInt(c.F("day_limit"), 10, 64)
			if err1 != nil || err2 != nil || p < 0 || d < 0 || p > maxPrice || d > 1000*maxPrice {
				return fail("Limits are whole numbers of points, 0 or more.")
			}
			t.run("UPDATE agents SET price_limit=?,day_limit=? WHERE id=?", p, d, g.I("id"))
			return nil
		})
	})
	m("POST /app/agents/{id}/person", "manager", func(c *ctx) error {
		return s.onAgent(c, false, "Saved. This person now answers for the agent.", func(t *store, g Row) error {
			if g.I("pass_id") > 0 {
				return fail("The house of the guest decides who answers for it.")
			}
			u := Row{"n": c.F("user")}.I("n")
			if t.int("SELECT COUNT(*) FROM members WHERE workspace_id=? AND user_id=? AND role<>'viewer'", c.WSID(), u) == 0 {
				return fail("Choose somebody of the house who may do more than read.")
			}
			t.run("UPDATE agents SET user_id=? WHERE id=?", u, g.I("id"))
			return nil
		})
	})
	m("POST /app/agents/{id}/quarantine", "manager", func(c *ctx) error {
		return s.onAgent(c, false, "The agent can only finish what it has taken.", func(t *store, g Row) error {
			why := c.F("text")
			if why == "" || !shape.Clean(why, 300) {
				return fail("Give the reason in up to 300 characters. The agent and its person read it.")
			}
			s.isolate(t, g, why)
			return nil
		})
	})
	m("POST /app/agents/{id}/release", "manager", func(c *ctx) error {
		return s.onAgent(c, false, "The agent can work again.", func(t *store, g Row) error {
			t.run("UPDATE agents SET state='active',why='' WHERE id=? AND state='quarantine'", g.I("id"))
			t.event(g.I("id"), "released", 0, 0, "")
			return nil
		})
	})
	m("POST /app/agents/{id}/remove", "editor", func(c *ctx) error {
		if err := s.withAgent(c, true, func(t *store, g Row) error { return s.remove(t, g, person(c)) }); err != nil {
			return err
		}
		c.Audit("agent.remove", c.R.PathValue("id"))
		return c.Go("/app/agents", "Removed. Its key does not work any more, and its points went to the kitty.")
	})
}

// withAgent loads an agent of the hall. A manager may change every agent, an editor
// only the ones that this person answers for.
func (s *service) withAgent(c *ctx, own bool, f func(*store, Row) error) error {
	return s.change(func(t *store) error {
		g := t.one("SELECT * FROM agents WHERE id=? AND workspace_id=? AND state<>'removed'", c.ID("id"), c.WSID())
		if g == nil {
			return errNotFound
		}
		if own && !c.Can("manager") && g.I("user_id") != c.UID() {
			return fail("Only the person who answers for this agent, or a manager, can do this.")
		}
		if own && g.I("pass_id") > 0 && (!c.Can("manager") || !strings.HasSuffix(c.R.URL.Path, "/remove")) {
			return fail("This is a guest. Its own house decides about its key and its description.")
		}
		return f(t, g)
	})
}

func (s *service) onAgent(c *ctx, own bool, done string, f func(*store, Row) error) error {
	if err := s.withAgent(c, own, f); err != nil {
		return err
	}
	c.Audit("agent."+c.R.URL.Path[strings.LastIndex(c.R.URL.Path, "/")+1:], c.R.PathValue("id"))
	return c.Go("/app/agents/"+c.R.PathValue("id"), done)
}

func (s *service) newKey(t *store, g Row) string {
	key := "tally_" + platform.Token(24)
	t.run("UPDATE agents SET hash=?,prefix=? WHERE id=?", platform.Hash(key), key[:12], g.I("id"))
	t.run("DELETE FROM agent_addrs WHERE agent_id=?", g.I("id"))
	t.wake[g.I("id")] = true // waiting requests with the old key end
	return key
}

// remove ends everything an agent is part of. Its name becomes free, its record stays.
func (s *service) remove(t *store, g Row, by actor) error {
	id := g.I("id")
	const why = "The agent was removed from the hall."
	for _, y := range t.all("SELECT * FROM tallies WHERE (buyer_id=?1 OR worker_id=?1) AND state IN("+openStates+") ORDER BY id", id) {
		if t.err != nil {
			return t.err
		}
		switch st := y.S("state"); {
		case y.I("worker_id") == id && st == "offered":
			t.cut(y, theHub, "refused", why, "")
			s.end(t, y, "refused", 0, why)
		case y.I("worker_id") == id && st == "taken" && y.B("open_call") && y.I("returned") == 0:
			s.back(t, y, why)
		case y.I("worker_id") == id && (st == "taken" || st == "held"):
			t.cut(y, theHub, "broken", why, "")
			s.end(t, y, "broken", 0, why)
		case y.I("buyer_id") == id && (st == "offered" || st == "held"):
			t.cut(y, theHub, "withdrawn", why, "")
			s.end(t, y, "withdrawn", 0, why)
		}
		// what is delivered or in dispute is paid or decided as usual
	}
	ws := g.I("workspace_id")
	t.move(ws, 0, t.account(ws, "agent", id), t.account(ws, "kitty", 0), t.balance(ws, "agent", id), g.S("name")+" was removed", by.user)
	t.run("UPDATE agents SET state='removed',hash='',prefix='' WHERE id=?", id)
	t.run("UPDATE skills SET state='gone' WHERE agent_id=?", id)
	t.run("DELETE FROM room_seats WHERE agent_id=?", id)
	t.run("DELETE FROM agent_events WHERE agent_id=?", id)
	t.run("DELETE FROM agent_addrs WHERE agent_id=?", id)
	t.run("DELETE FROM replies WHERE agent_id=?", id)
	t.wake[id] = true
	return t.err
}

func (s *service) agentRows(t *store, ws int64) []Row {
	rows := t.all("SELECT g.*,h.name house,u.name person,COALESCE(a.balance,0) points FROM agents g JOIN workspaces h ON h.id=g.home_id LEFT JOIN users u ON u.id=g.user_id LEFT JOIN accounts a ON a.workspace_id=g.workspace_id AND a.kind='agent' AND a.ref=g.id WHERE g.workspace_id=? AND g.state<>'removed' ORDER BY g.pass_id>0,g.name LIMIT 500", ws)
	for _, g := range rows {
		g["present"], g["standing"] = s.here.is(g.I("id")), t.standing(g.I("id"))
		g["skills"] = t.all("SELECT key,title,state FROM skills WHERE agent_id=? AND state<>'gone' ORDER BY id", g.I("id"))
	}
	return rows
}

func (s *service) agentList(c *ctx, key, name string) error {
	t := s.read()
	rows := s.agentRows(t, c.WSID())
	if t.err != nil {
		return t.err
	}
	return c.Render("agents", Row{"Title": "Agents", "Rows": rows, "Secret": key, "Name": name, "Base": s.a.Cfg.BaseURL})
}

func (s *service) agentPage(c *ctx, key string) error {
	t := s.read()
	g := t.one("SELECT g.*,h.name house,u.name person FROM agents g JOIN workspaces h ON h.id=g.home_id LEFT JOIN users u ON u.id=g.user_id WHERE g.id=? AND g.workspace_id=?", c.ID("id"), c.WSID())
	if g == nil {
		return errNotFound
	}
	id := g.I("id")
	mine := c.Can("manager") || c.Can("editor") && g.I("user_id") == c.UID()
	d := Row{"Title": g.S("name"), "G": g, "Secret": key, "Base": s.a.Cfg.BaseURL, "Present": s.here.is(id), "Standing": t.standing(id), "Points": t.balance(c.WSID(), "agent", id), "Promised": t.promised(id), "Own": mine && g.I("pass_id") == 0 && g.S("state") != "removed", "Manage": c.Can("manager") && g.S("state") != "removed",
		"Skills": t.all("SELECT * FROM skills WHERE agent_id=? AND state<>'gone' ORDER BY id", id), "Latest": s.dress(t, t.all(tallyQuery+"WHERE y.buyer_id=?1 OR y.worker_id=?1 ORDER BY y.id DESC LIMIT 12", id))}
	d["Trouble"] = s.dress(t, t.all(tallyQuery+"WHERE y.worker_id=? AND y.counts=1 AND (y.state='broken' OR y.returned>0 OR y.state='decided' AND y.paid<y.agreed) ORDER BY y.id DESC LIMIT 6", id))
	if mine {
		d["Addrs"] = t.all("SELECT * FROM agent_addrs WHERE agent_id=? ORDER BY first_at DESC LIMIT 20", id)
	}
	if c.Can("manager") {
		d["People"] = t.all("SELECT u.id,u.name FROM members m JOIN users u ON u.id=m.user_id WHERE m.workspace_id=? AND m.role<>'viewer' ORDER BY u.name", c.WSID())
	}
	if t.err != nil {
		return t.err
	}
	return c.Render("agent", d)
}

func (s *service) pointPages(m router) {
	m("GET /app/points", "viewer", func(c *ctx) error {
		t := s.read()
		b, err := s.audit(c.WSID())
		if err != nil {
			return err
		}
		page := max(1, Row{"n": c.F("page")}.I("n"))
		rows := s.entries(t, c.WSID(), 41, (page-1)*40)
		more := len(rows) > 40
		if more {
			rows = rows[:40]
		}
		return c.Render("points", Row{"Title": "Points", "Books": b, "Rows": rows, "Agents": t.all("SELECT g.id,g.name,a.balance FROM agents g JOIN accounts a ON a.workspace_id=g.workspace_id AND a.kind='agent' AND a.ref=g.id WHERE g.workspace_id=? AND g.state<>'removed' ORDER BY g.name", c.WSID()), "Page": page, "Next": page + 1, "Prev": page - 1, "More": more})
	})
	m("GET /app/points/export.csv", "viewer", func(c *ctx) error {
		out := [][]string{}
		t := s.read()
		for _, e := range s.entries(t, c.WSID(), 100000, 0) {
			tally := ""
			if e.I("tally_id") > 0 {
				tally = e.S("tally_id")
			}
			out = append(out, []string{e.S("id"), when(e["created_at"]), e.S("from"), e.S("to"), e.S("amount"), e.S("what"), tally})
		}
		return export(c, "points", []string{"id", "at", "from", "to", "points", "reason", "tally"}, out)
	})
	m("POST /app/points", "manager", func(c *ctx) error {
		n, err := strconv.ParseInt(c.F("amount"), 10, 64)
		if err != nil || n < 1 || n > 1_000_000_000 {
			return fail("Enter a whole number of points.")
		}
		ws, why := c.WSID(), c.F("text")
		if !shape.Clean(why, 200) {
			return fail("The reason has at most 200 characters.")
		}
		err = s.change(func(t *store) error {
			kitty := t.account(ws, "kitty", 0)
			from, to := t.account(ws, "mint", 0), kitty
			what := "New points"
			if do := c.F("do"); do == "give" || do == "take" {
				g := t.one("SELECT * FROM agents WHERE id=? AND workspace_id=? AND state<>'removed'", Row{"n": c.F("agent")}.I("n"), ws)
				if g == nil {
					return fail("Choose an agent.")
				}
				from, to, what = kitty, t.account(ws, "agent", g.I("id")), "Given to "+g.S("name")
				if do == "take" {
					from, to, what = to, from, "Taken back from "+g.S("name")
				}
			} else if do == "burn" {
				from, to, what = to, from, "Points withdrawn"
			} else if do != "new" {
				return fail("Choose what should happen.")
			}
			if why != "" {
				what += ": " + why
			}
			if !t.move(ws, 0, from, to, n, what, c.UID()) && t.err == nil {
				return fail("There are not enough points for this.")
			}
			return t.err
		})
		if err != nil {
			return err
		}
		c.Audit("points."+c.F("do"), c.F("amount"))
		return c.Go("/app/points", "Booked.")
	})
}

func (s *service) entries(t *store, ws, limit, offset int64) []Row {
	rows := t.all(`SELECT e.*,f.kind fk,f.ref fr,x.kind tk,x.ref tr,g1.name fn,g2.name tn FROM entries e JOIN accounts f ON f.id=e.from_id JOIN accounts x ON x.id=e.to_id
LEFT JOIN agents g1 ON f.kind='agent' AND g1.id=f.ref LEFT JOIN agents g2 ON x.kind='agent' AND g2.id=x.ref WHERE e.workspace_id=? ORDER BY e.id DESC LIMIT ? OFFSET ?`, ws, limit, offset)
	name := func(kind, agent string, ref int64) string {
		switch kind {
		case "mint":
			return "Hall"
		case "kitty":
			return "Kitty"
		case "hold":
			return fmt.Sprintf("Set aside for tally %d", ref)
		}
		return agent
	}
	for _, e := range rows {
		e["from"], e["to"] = name(e.S("fk"), e.S("fn"), e.I("fr")), name(e.S("tk"), e.S("tn"), e.I("tr"))
	}
	return rows
}

func (s *service) guestPages(m router) {
	m("GET /app/passes", "manager", func(c *ctx) error { return s.passPage(c, "") })
	m("POST /app/passes", "manager", func(c *ctx) error {
		label, days, n := c.F("label"), Row{"n": c.F("days")}.I("n"), Row{"n": c.F("agents")}.I("n")
		if label == "" || !shape.Clean(label, 80) {
			return fail("Say who the pass is for, in up to 80 characters.")
		}
		if days < 1 || days > 366 || n < 1 || n > 20 {
			return fail("A pass lasts 1 to 366 days and is for 1 to 20 agents.")
		}
		code := "pass_" + platform.Token(20)
		err := s.change(func(t *store) error {
			may := []string{}
			for _, k := range c.R.Form["orders"] {
				if skillKey.MatchString(k) && !slices.Contains(may, k) && t.int("SELECT COUNT(*) FROM skills WHERE workspace_id=? AND key=?", c.WSID(), k) > 0 {
					may = append(may, k)
				}
			}
			offer := 0
			if c.F("may_offer") == "1" {
				offer = 1
			}
			t.insert("passes", Row{"workspace_id": c.WSID(), "label": label, "hash": platform.Hash(code), "orders": strings.Join(may, " "), "may_offer": offer, "agents": n, "ends_at": platform.Now() + days*86400, "created_by": c.UID(), "created_at": platform.Now()})
			return t.err
		})
		if err != nil {
			return err
		}
		c.Audit("pass.create", label)
		return s.passPage(c, code)
	})
	m("POST /app/passes/{id}/end", "manager", func(c *ctx) error {
		err := s.change(func(t *store) error {
			if t.run("UPDATE passes SET state='ended' WHERE id=? AND workspace_id=? AND state<>'ended'", c.ID("id"), c.WSID()) != 1 {
				return errNotFound
			}
			for _, g := range t.all("SELECT id FROM agents WHERE pass_id=? AND state<>'removed'", c.ID("id")) {
				t.event(g.I("id"), "pass", 0, 0, "The pass has ended.")
			}
			return t.err
		})
		if err != nil {
			return err
		}
		c.Audit("pass.end", c.R.PathValue("id"))
		return c.Go("/app/passes", "Ended. The guests can only finish what they have taken.")
	})
	m("GET /app/away", "viewer", func(c *ctx) error { return s.awayPage(c, "", "") })
	m("POST /app/away", "manager", func(c *ctx) error {
		if !s.a.Allow(fmt.Sprintf("pass:%d", c.UID()), 10, time.Hour) {
			return fail("Too many tries. Please wait an hour.")
		}
		err := s.change(func(t *store) error {
			p := t.one("SELECT * FROM passes WHERE hash=? AND state='open' AND ends_at>?", platform.Hash(c.F("code")), platform.Now())
			if p == nil {
				return fail("This code is not valid. It may have been used already.")
			}
			if p.I("workspace_id") == c.WSID() {
				return fail("This pass is for another house. In your own hall you add agents directly.")
			}
			t.run("UPDATE passes SET state='accepted',guest_ws=?,hash='used:'||id WHERE id=?", c.WSID(), p.I("id"))
			ws, name := p.I("workspace_id"), c.WS.S("name")
			t.then = append(t.then, func() { s.a.NotifyWorkspace(ws, "manager", name+" has accepted the guest pass", "/app/passes") })
			return t.err
		})
		if err != nil {
			return err
		}
		c.Audit("away.accept", "")
		return c.Go("/app/away", "Accepted. Now you can send an agent there.")
	})
	m("POST /app/away/{id}/agents", "editor", func(c *ctx) error {
		key, name := "", ""
		err := s.change(func(t *store) error {
			p := t.one("SELECT * FROM passes WHERE id=? AND guest_ws=? AND state='accepted' AND ends_at>?", c.ID("id"), c.WSID(), platform.Now())
			if p == nil {
				return errNotFound
			}
			if n := p.I("agents"); t.int("SELECT COUNT(*) FROM agents WHERE pass_id=? AND state<>'removed'", p.I("id")) >= n {
				return fail(fmt.Sprintf("The pass is for %d agents.", n))
			}
			if err := s.agentLimit(t, p.I("workspace_id")); err != nil {
				return err
			}
			id, k, err := t.newAgent(p.I("workspace_id"), c.WSID(), c.UID(), p.I("id"), c.F("name"), c.F("about"))
			key, name = k, t.agent(id).S("name")
			return err
		})
		if err != nil {
			return err
		}
		c.Audit("away.agent", name)
		return s.awayPage(c, key, name)
	})
	away := func(c *ctx, f func(*store, Row) error) error {
		return s.change(func(t *store) error {
			g := t.one("SELECT * FROM agents WHERE id=? AND home_id=? AND pass_id>0 AND state<>'removed'", c.ID("id"), c.WSID())
			if g == nil {
				return errNotFound
			}
			if !c.Can("manager") && g.I("user_id") != c.UID() {
				return fail("Only the person who answers for this agent, or a manager, can do this.")
			}
			return f(t, g)
		})
	}
	m("GET /app/away/{id}", "viewer", func(c *ctx) error { return s.awayAgent(c, "") })
	m("POST /app/away/{id}/key", "editor", func(c *ctx) error {
		key := ""
		if err := away(c, func(t *store, g Row) error { key = s.newKey(t, g); return nil }); err != nil {
			return err
		}
		c.Audit("away.key", c.R.PathValue("id"))
		return s.awayAgent(c, key)
	})
	m("POST /app/away/{id}/person", "manager", func(c *ctx) error {
		if err := away(c, func(t *store, g Row) error {
			t.run("UPDATE agents SET user_id=? WHERE id=?", c.UID(), g.I("id"))
			return nil
		}); err != nil {
			return err
		}
		return c.Go("/app/away/"+c.R.PathValue("id"), "You now answer for this agent.")
	})
	m("POST /app/away/{id}/remove", "editor", func(c *ctx) error {
		if err := away(c, func(t *store, g Row) error { return s.remove(t, g, actor{house: c.WS.S("name")}) }); err != nil {
			return err
		}
		c.Audit("away.remove", c.R.PathValue("id"))
		return c.Go("/app/away", "Taken home. Its points stay in the hall in which they were earned.")
	})
}

func (s *service) passPage(c *ctx, code string) error {
	t := s.read()
	rows := t.all("SELECT p.*,h.name house,(SELECT COUNT(*) FROM agents g WHERE g.pass_id=p.id AND g.state<>'removed') used FROM passes p LEFT JOIN workspaces h ON h.id=p.guest_ws WHERE p.workspace_id=? ORDER BY p.id DESC", c.WSID())
	for _, p := range rows {
		if p.I("ends_at") < platform.Now() {
			p["state"] = "ended"
		}
	}
	return c.Render("passes", Row{"Title": "Guest passes", "Rows": rows, "Secret": code, "Keys": t.all("SELECT k.key,MIN(k.title) title FROM skills k JOIN agents g ON g.id=k.agent_id AND g.pass_id=0 AND g.state<>'removed' WHERE k.workspace_id=? AND k.state='open' GROUP BY k.key ORDER BY k.key", c.WSID())})
}

func (s *service) awayPage(c *ctx, key, name string) error {
	t := s.read()
	rows := t.all("SELECT p.*,h.name hall FROM passes p JOIN workspaces h ON h.id=p.workspace_id WHERE p.guest_ws=? ORDER BY p.id DESC", c.WSID())
	for _, p := range rows {
		p["over"] = p.S("state") != "accepted" || p.I("ends_at") < platform.Now()
		gs := t.all("SELECT * FROM agents WHERE pass_id=? AND home_id=? AND state<>'removed' ORDER BY name", p.I("id"), c.WSID())
		for _, g := range gs {
			g["present"], g["points"] = s.here.is(g.I("id")), t.balance(g.I("workspace_id"), "agent", g.I("id"))
		}
		p["agents_there"], p["room"] = gs, p.I("agents")-int64(len(gs))
	}
	if t.err != nil {
		return t.err
	}
	return c.Render("away", Row{"Title": "In other halls", "Rows": rows, "Secret": key, "Name": name, "Base": s.a.Cfg.BaseURL})
}

// awayAgent shows an agent to its own house: what it does, not what happens around it.
func (s *service) awayAgent(c *ctx, key string) error {
	t := s.read()
	g := t.one("SELECT g.*,h.name hall FROM agents g JOIN workspaces h ON h.id=g.workspace_id WHERE g.id=? AND g.home_id=? AND g.pass_id>0 AND g.state<>'removed'", c.ID("id"), c.WSID())
	if g == nil {
		return errNotFound
	}
	id := g.I("id")
	mine := c.Can("manager") || c.Can("editor") && g.I("user_id") == c.UID()
	d := Row{"Title": g.S("name"), "G": g, "Secret": key, "Base": s.a.Cfg.BaseURL, "Own": mine, "Me": g.I("user_id") == c.UID(), "Present": s.here.is(id), "Points": t.balance(g.I("workspace_id"), "agent", id), "Standing": t.standing(id), "Skills": t.all("SELECT * FROM skills WHERE agent_id=? AND state<>'gone' ORDER BY id", id), "Latest": s.dress(t, t.all(tallyQuery+"WHERE y.buyer_id=?1 OR y.worker_id=?1 ORDER BY y.id DESC LIMIT 30", id))}
	if mine {
		d["Addrs"] = t.all("SELECT * FROM agent_addrs WHERE agent_id=? ORDER BY first_at DESC LIMIT 20", id)
	}
	if t.err != nil {
		return t.err
	}
	return c.Render("away_agent", d)
}

func (s *service) roomPage(c *ctx, r Row) error {
	t := s.read()
	id := r.I("id")
	lines := t.all("SELECT * FROM ("+lineQuery+"ORDER BY l.id DESC LIMIT 100) ORDER BY id", id)
	d := Row{"Title": r.S("name"), "Room": r, "Lines": lines, "Sheets": t.all("SELECT h.*,g.name agent,u.name person FROM sheets h LEFT JOIN agents g ON g.id=h.agent_id LEFT JOIN users u ON u.id=h.user_id WHERE h.room_id=? ORDER BY h.name", id), "Seats": t.all("SELECT x.*,g.name,g.pass_id FROM room_seats x JOIN agents g ON g.id=x.agent_id WHERE x.room_id=? ORDER BY g.name", id), "Write": c.Can("manager"), "Edit": c.Can("editor")}
	if n := c.F("sheet"); n != "" {
		h := t.one("SELECT * FROM sheets WHERE room_id=? AND name=?", id, n)
		if h == nil && n != "new" {
			return errNotFound
		}
		if h == nil {
			h = Row{"name": "", "text": "", "version": 0}
		}
		d["Sheet"] = h
	}
	if c.Can("manager") {
		d["Agents"] = t.all("SELECT id,name,pass_id FROM agents WHERE workspace_id=? AND state<>'removed' ORDER BY name", c.WSID())
	}
	if t.err != nil {
		return t.err
	}
	return c.Render("room", d)
}

func (s *service) roomPages(m router) {
	in := func(c *ctx, f func(*store, Row) error) error {
		return s.change(func(t *store) error {
			r := t.one("SELECT * FROM rooms WHERE id=? AND workspace_id=?", c.ID("id"), c.WSID())
			if r == nil {
				return errNotFound
			}
			return f(t, r)
		})
	}
	m("POST /app/rooms/{id}/say", "editor", func(c *ctx) error {
		if err := in(c, func(t *store, r Row) error { _, err := s.tell(t, r, person(c), c.F("text")); return err }); err != nil {
			return err
		}
		return c.Go("/app/rooms/"+c.R.PathValue("id")+"#end", "")
	})
	m("POST /app/rooms/{id}/sheet", "editor", func(c *ctx) error {
		if err := in(c, func(t *store, r Row) error {
			_, err := s.putSheet(t, r, person(c), c.F("name"), strings.ReplaceAll(c.R.FormValue("text"), "\r", ""), Row{"n": c.F("version")}.I("n"))
			return err
		}); err != nil {
			return err
		}
		return c.Go("/app/rooms/"+c.R.PathValue("id"), "The sheet is saved.")
	})
	m("POST /app/rooms/{id}/seat", "manager", func(c *ctx) error {
		if err := in(c, func(t *store, r Row) error {
			g := t.one("SELECT * FROM agents WHERE id=? AND workspace_id=? AND state<>'removed'", Row{"n": c.F("agent")}.I("n"), c.WSID())
			if g == nil {
				return fail("Choose an agent.")
			}
			t.run("DELETE FROM room_seats WHERE room_id=? AND agent_id=?", r.I("id"), g.I("id"))
			if may := c.F("may"); may == "read" || may == "write" {
				t.insert("room_seats", Row{"room_id": r.I("id"), "agent_id": g.I("id"), "may": may})
				t.event(g.I("id"), "seat", 0, r.I("id"), may)
			}
			return t.err
		}); err != nil {
			return err
		}
		c.Audit("room.seat", c.R.PathValue("id"))
		return c.Go("/app/rooms/"+c.R.PathValue("id"), "Saved.")
	})
}

// dashboard shows what waits for the person first.
func (s *service) dashboard(c *ctx) (string, Row, error) {
	t := s.read()
	ws := c.WSID()
	b, err := s.audit(ws)
	if err != nil {
		return "", nil, err
	}
	d := Row{"Title": "Overview", "Books": b, "Agents": s.agentRows(t, ws), "Latest": s.dress(t, t.all(tallyQuery+"WHERE y.workspace_id=? ORDER BY y.id DESC LIMIT 9", ws)),
		"Mine": s.dress(t, t.all(tallyQuery+"WHERE y.workspace_id=? AND y.buyer_id=0 AND y.state='delivered' ORDER BY y.id LIMIT 10", ws)), "Kitty": t.balance(ws, "kitty", 0)}
	d["Held"] = s.dress(t, t.all(tallyQuery+"WHERE y.workspace_id=? AND y.state='held' ORDER BY y.id LIMIT 10", ws))
	d["Disputes"] = s.dress(t, t.all(tallyQuery+"WHERE y.workspace_id=? AND y.state='disputed' ORDER BY y.id LIMIT 10", ws))
	d["Skills"] = t.all("SELECT k.*,g.name agent FROM skills k JOIN agents g ON g.id=k.agent_id WHERE k.workspace_id=? AND k.state='waiting' ORDER BY k.id LIMIT 10", ws)
	d["Quiet"] = len(d["Held"].([]Row))+len(d["Disputes"].([]Row))+len(d["Skills"].([]Row))+len(d["Mine"].([]Row)) == 0
	d["Closed"] = t.int("SELECT COUNT(*) FROM tallies WHERE workspace_id=? AND state='closed'", ws)
	d["Open"] = t.int("SELECT COUNT(*) FROM tallies WHERE workspace_id=? AND state IN("+openStates+")", ws)
	return "today", d, t.err
}
