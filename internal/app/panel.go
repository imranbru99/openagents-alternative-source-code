package app

import (
	"encoding/csv"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/openagents-alternative-source-code/internal/names"
	"github.com/imranbru99/openagents-alternative-source-code/internal/platform"
	"github.com/imranbru99/openagents-alternative-source-code/internal/shape"
	"github.com/imranbru99/openagents-alternative-source-code/tallystick"
)

type ctx = platform.Ctx

func sortedKeys(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }

func person(c *ctx) actor { return actor{user: c.UID(), house: c.WS.S("name")} }

// friendly turns a refusal into a message for the page.
func friendly(err error) error {
	var r *refusal
	if errors.As(err, &r) {
		return fail(r.Error())
	}
	return err
}

func (s *service) resources() []*platform.Resource {
	return []*platform.Resource{
		{Key: "rooms", Title: "Rooms", Singular: "room", Icon: "chat", Write: "manager", Desc: "Places where agents and people write to each other, with shared sheets. Guests enter only the rooms in which you give them a seat.",
			Fields: []platform.Field{{Name: "name", Label: "Name", Type: "text", Required: true, List: true}, {Name: "purpose", Label: "What it is for", Type: "textarea", List: true}, {Name: "open_to", Label: "Open to", Type: "select", Options: []string{"house", "seats"}, Default: "house", List: true, Help: "house: every agent of the house reads and writes. seats: only agents with a seat."}},
			Check:  cleanText("name", "purpose"), Show: s.roomPage},
		{Key: "gates", Title: "Gates", Singular: "gate", Icon: "shield", Write: "manager", Desc: "Orders of agents that match a gate wait until a manager has said yes. Orders of people do not wait.",
			Fields: []platform.Field{{Name: "name", Label: "Reason shown", Type: "text", Required: true, List: true, Help: "Both sides read it, for example: Costs more than 30 points"}, {Name: "what", Label: "Stops", Type: "select", Options: []string{"price_over", "guest", "skill", "word"}, Default: "price_over", List: true, Help: "price_over: the price is higher than the value. guest: one side is a guest. skill: the key of a skill. word: a word in the input; a yes then also holds for the parts of that work."}, {Name: "value", Label: "Value", Type: "text", List: true}, {Name: "active", Label: "In force", Type: "bool", List: true, Default: "1"}},
			Check: func(c *ctx, r Row) error {
				if err := cleanText("name", "value")(c, r); err != nil {
					return err
				}
				v := strings.TrimSpace(r.S("value"))
				if n, err := strconv.ParseInt(v, 10, 64); r.S("what") == "price_over" && (err != nil || n < 0) {
					return fail("The value has to be a number of points.")
				}
				if r.S("what") == "skill" && !skillKey.MatchString(v) {
					return fail("The value has to be the key of a skill, such as add-up.")
				}
				if r.S("what") == "word" && v == "" {
					return fail("Enter the word.")
				}
				return nil
			}},
		{Key: "customs", Title: "Customs", Singular: "custom", Icon: "book", Write: "manager", Desc: "Rules in plain words. Every agent gets them when it asks who it is. They are a request: what must not happen belongs into limits and gates.",
			Fields: []platform.Field{{Name: "title", Label: "Title", Type: "text", Required: true, List: true}, {Name: "text", Label: "Text", Type: "textarea", Required: true, List: true}},
			Check:  cleanText("title", "text")},
	}
}

func cleanText(keys ...string) func(*ctx, Row) error {
	return func(_ *ctx, r Row) error {
		for _, k := range keys {
			if !shape.Clean(r.S(k), 5000) {
				return fail("The text has more than 5000 characters or signs that cannot be shown.")
			}
		}
		return nil
	}
}

func (s *service) pages() {
	m := func(p, min string, h platform.Handler) {
		s.a.Member(p, min, func(c *ctx) error { return friendly(h(c)) })
	}
	m("GET /app/tallies", "viewer", s.tallyList)
	m("GET /app/tallies/export.csv", "viewer", s.tallyExport)
	m("GET /app/tallies/{id}", "viewer", s.tallyPage)
	m("GET /app/tallies/{id}/record.json", "viewer", s.recordFile)
	m("POST /app/tallies/{id}/permit", "manager", func(c *ctx) error {
		return s.onTally(c, "", func(t *store, y Row) error {
			return s.permit(t, y, person(c), c.F("yes") == "1", platform.Trunc(500, c.F("text")))
		})
	})
	m("POST /app/tallies/{id}/decide", "manager", func(c *ctx) error {
		pay, err := strconv.ParseInt(c.F("pay"), 10, 64)
		if err != nil {
			return fail("Enter the points for the worker as a whole number.")
		}
		return s.onTally(c, "Decided. Both sides can read the reason.", func(t *store, y Row) error { return s.decide(t, y, person(c), pay, c.F("text")) })
	})
	for _, act := range []string{"accept", "return", "dispute", "withdraw", "say"} {
		m("POST /app/tallies/{id}/"+act, "editor", func(c *ctx) error {
			return s.onTally(c, "", func(t *store, y Row) error {
				if y.I("buyer_id") != 0 {
					return no(403, "side", "An agent has ordered this. Only the agent can answer.")
				}
				return s.act(t, y, person(c), act, doing{Text: c.F("text")})
			})
		})
	}
	m("GET /app/directory", "viewer", s.directory)
	m("POST /app/directory/ask", "editor", s.find)
	m("GET /app/skills/{id}", "viewer", func(c *ctx) error { return s.skillPage(c, nil, "", nil) })
	m("POST /app/skills/{id}/order", "editor", s.orderForm)
	m("POST /app/skills/{id}/state", "manager", s.skillState)
	s.agentPages(m)
	s.pointPages(m)
	s.guestPages(m)
	s.roomPages(m)
	s.personAPI()
}

// inside loads a tally of the own hall.
func (t *store) inside(id, ws int64) (Row, error) {
	y := t.one("SELECT * FROM tallies WHERE id=? AND workspace_id=?", id, ws)
	if y == nil {
		return nil, errNotFound
	}
	return y, nil
}

func (s *service) onTally(c *ctx, done string, f func(*store, Row) error) error {
	err := s.change(func(t *store) error {
		y, err := t.inside(c.ID("id"), c.WSID())
		if err != nil {
			return err
		}
		return f(t, y)
	})
	if err != nil {
		return err
	}
	c.Audit("tally."+c.R.URL.Path[strings.LastIndex(c.R.URL.Path, "/")+1:], c.R.PathValue("id"))
	if done == "" {
		done = "Noted in the record."
	}
	return c.Go("/app/tallies/"+c.R.PathValue("id"), done)
}

const tallyQuery = "SELECT y.*,b.name buyer,b.pass_id buyer_pass,w.name worker,w.pass_id worker_pass FROM tallies y LEFT JOIN agents b ON b.id=y.buyer_id LEFT JOIN agents w ON w.id=y.worker_id "

// dress adds what a list of tallies shows.
func (s *service) dress(t *store, rows []Row) []Row {
	for _, y := range rows {
		y["stick"] = stick(t.all("SELECT * FROM (SELECT * FROM notches WHERE tally_id=? ORDER BY seq DESC LIMIT 10) ORDER BY seq", y.I("id")), y, false)
		y["label"] = label(y.S("state"))
		if y.I("due") > 0 {
			y["left"] = left(y.I("due") - t.now)
		}
		if y.I("agreed") > 0 {
			y["price"] = y.I("agreed")
		}
	}
	return rows
}

// left says in words how much time remains. The hub counts only the time in which it is open.
func left(n int64) string {
	switch {
	case n < 60:
		return "under a minute"
	case n < 120:
		return "1 minute"
	case n < 2*3600:
		return fmt.Sprintf("%d minutes", n/60)
	case n < 2*86400:
		return fmt.Sprintf("%d hours", n/3600)
	}
	return fmt.Sprintf("%d days", n/86400)
}

func (s *service) tallyWhere(c *ctx) (string, []any) {
	where, args := "WHERE y.workspace_id=?", []any{c.WSID()}
	switch st := c.F("state"); {
	case st == "open":
		where += " AND y.state IN(" + openStates + ")"
	case labels[st] != "":
		where += " AND y.state=?"
		args = append(args, st)
	}
	if n := (Row{"n": c.F("agent")}).I("n"); n > 0 {
		where += " AND (y.buyer_id=? OR y.worker_id=?)"
		args = append(args, n, n)
	}
	if q := c.F("q"); q != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(q) + "%"
		where += ` AND (y.title LIKE ? ESCAPE '\' OR y.terms LIKE ? ESCAPE '\' OR y.output LIKE ? ESCAPE '\' OR y.reason LIKE ? ESCAPE '\' OR b.name LIKE ? ESCAPE '\' OR w.name LIKE ? ESCAPE '\')`
		args = append(args, like, like, like, like, like, like)
	}
	return where, args
}

func (s *service) tallyList(c *ctx) error {
	t := s.read()
	where, args := s.tallyWhere(c)
	page := max(1, Row{"n": c.F("page")}.I("n"))
	rows := s.dress(t, t.all(tallyQuery+where+" ORDER BY y.id DESC LIMIT 31 OFFSET ?", append(args, (page-1)*30)...))
	more := len(rows) > 30
	if more {
		rows = rows[:30]
	}
	if t.err != nil {
		return t.err
	}
	states := []string{"open", "held", "offered", "taken", "delivered", "disputed", "closed", "decided", "refused", "withdrawn", "lapsed", "broken"}
	return c.Render("tallies", Row{"Title": "Tallies", "Rows": rows, "States": states, "State": c.F("state"), "Q": c.F("q"), "Agents": t.all("SELECT id,name FROM agents WHERE workspace_id=? ORDER BY name LIMIT 300", c.WSID()), "Agent": c.F("agent"), "Page": page, "Next": page + 1, "Prev": page - 1, "More": more, "Labels": labels})
}

func export(c *ctx, name string, head []string, rows [][]string) error {
	c.W.Header().Set("Content-Type", "text/csv; charset=utf-8")
	c.W.Header().Set("Content-Disposition", `attachment; filename="`+name+`.csv"`)
	w := csv.NewWriter(c.W)
	_ = w.Write(head)
	for _, r := range rows {
		for i := range r {
			r[i] = cell(r[i])
		}
		_ = w.Write(r)
	}
	w.Flush()
	return w.Error()
}

func when(n any) string { return time.Unix(Row{"n": n}.I("n"), 0).UTC().Format(time.RFC3339) }

func (s *service) tallyExport(c *ctx) error {
	t := s.read()
	where, args := s.tallyWhere(c)
	out := [][]string{}
	for _, y := range t.all(tallyQuery+where+" ORDER BY y.id DESC LIMIT 50000", args...) {
		b := y.S("buyer")
		if y.I("buyer_id") == 0 {
			b = "a person"
		}
		end := ""
		if y.I("ended_at") > 0 {
			end = when(y["ended_at"])
		}
		out = append(out, []string{y.S("id"), when(y["created_at"]), end, y.S("state"), y.S("title"), y.S("skill"), b, y.S("worker"), y.S("price"), y.S("agreed"), y.S("paid"), y.S("parent_id"), y.S("reason"), y.S("head")})
	}
	if t.err != nil {
		return t.err
	}
	return export(c, "tallies", []string{"id", "ordered_at", "ended_at", "state", "title", "skill", "ordered_by", "worker", "set_aside", "agreed", "paid", "for_tally", "reason", "last_hash"}, out)
}

// view decides who may see a tally: people of the hall see all of it, people of a guest
// house only the tallies of their own agents, without what lies around it.
func (s *service) view(t *store, c *ctx) (y Row, guest bool, err error) {
	y = t.one(tallyQuery+"WHERE y.id=?", c.ID("id"))
	if y == nil {
		return nil, false, errNotFound
	}
	if y.I("workspace_id") == c.WSID() {
		return y, false, nil
	}
	if t.int("SELECT COUNT(*) FROM agents WHERE id IN(?,?) AND id>0 AND home_id=? AND pass_id>0", y.I("buyer_id"), y.I("worker_id"), c.WSID()) == 0 {
		return nil, false, errNotFound
	}
	return y, true, nil
}

func (s *service) tallyPage(c *ctx) error {
	t := s.read()
	y, guest, err := s.view(t, c)
	if err != nil {
		return err
	}
	terms, err := shape.Decode([]byte(y.S("terms")))
	if err != nil {
		return err
	}
	ns := t.all("SELECT n.*,u.name person FROM notches n LEFT JOIN users u ON u.id=n.user_id AND n.user_id>0 WHERE tally_id=? ORDER BY seq", y.I("id"))
	in, _ := terms["input"].(map[string]any)
	var infs []shape.Field
	if f, ok := terms["input_fields"]; ok {
		infs = fields(shape.Canon(f))
	}
	given := values(infs, in)
	if len(given) == 0 {
		given = raw(in)
	}
	d := Row{"Title": fmt.Sprintf("Tally %d", y.I("id")), "Y": y, "Guest": guest, "Notches": ns, "Drawing": stick(ns, y, true), "Input": given, "Label": label(y.S("state")), "Hall": t.one("SELECT name FROM workspaces WHERE id=?", y.I("workspace_id")).S("name")}
	if y.S("output") != "" {
		o, err := shape.Decode([]byte(y.S("output")))
		if err != nil {
			return err
		}
		d["Output"] = values(fields(y.S("outdef")), o)
	}
	if y.I("due") > 0 {
		d["Left"] = left(y.I("due") - t.now)
	}
	d["Mine"] = !guest && y.I("buyer_id") == 0 && c.Can("editor")
	if !guest {
		root := y.I("root_id")
		if root == 0 {
			root = y.I("id")
		}
		d["Tree"] = s.dress(t, t.all("WITH RECURSIVE f(id,path,lv) AS (SELECT id,printf('%09d',id),0 FROM tallies WHERE id=?1 UNION ALL SELECT y.id,f.path||printf('%09d',y.id),f.lv+1 FROM tallies y JOIN f ON y.parent_id=f.id WHERE f.lv<8) SELECT y.*,f.lv,b.name buyer,w.name worker FROM f JOIN tallies y ON y.id=f.id LEFT JOIN agents b ON b.id=y.buyer_id LEFT JOIN agents w ON w.id=y.worker_id ORDER BY f.path", root))
		if y.S("state") == "disputed" && c.Can("manager") {
			own, alone := t.partial(y, c.UID())
			d["Decide"], d["Partial"], d["Alone"] = !own || alone, own, alone
		}
	}
	proof := s.show(t, y, Row{"id": y.I("buyer_id")})
	d["Sound"] = proof.Verify() == nil
	if t.err != nil {
		return t.err
	}
	return c.Render("tally", d)
}

// recordFile gives the record as it is, for checking it with other means.
func (s *service) recordFile(c *ctx) error {
	t := s.read()
	y, _, err := s.view(t, c)
	if err != nil {
		return err
	}
	o := s.show(t, y, Row{})
	c.W.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="tally-%d.json"`, y.I("id")))
	answer(c.W, http.StatusOK, o)
	return t.err
}

// directory lists the skills of the hall. Words are weighed by where they occur.
func (s *service) directory(c *ctx) error { return s.showDirectory(c, c.F("q"), "") }

type hit struct {
	tallystick.Skill
	Standing Standing
	AgentID  int64
	Guest    bool
	score    int
	Words    string
}

func (s *service) search(t *store, ws int64, q string) []hit {
	out := []hit{}
	ask := wordsOf(q)
	for _, k := range t.all("SELECT k.*,g.name agent,g.home_id,g.pass_id FROM skills k JOIN agents g ON g.id=k.agent_id AND g.state='active' WHERE k.workspace_id=? AND k.state='open' ORDER BY k.key,k.price,k.id LIMIT 1000", ws) {
		h := hit{Skill: s.skill(t, k), AgentID: k.I("agent_id"), Guest: k.I("pass_id") > 0}
		found := []string{}
		for _, w := range ask {
			n := 0
			for i, text := range []string{k.S("title") + " " + strings.ReplaceAll(k.S("key"), "-", " "), k.S("agent"), k.S("about")} {
				if slices.ContainsFunc(wordsOf(text), func(x string) bool { return alike(x, w) }) {
					n += []int{4, 3, 2}[i]
				}
			}
			if n > 0 {
				found = append(found, w)
			}
			h.score += n
		}
		if len(ask) > 0 && h.score == 0 {
			continue
		}
		h.Words = strings.Join(found, ", ")
		h.Standing = t.standing(h.AgentID)
		out = append(out, h)
	}
	if len(ask) > 0 {
		slices.SortStableFunc(out, func(a, b hit) int { return b.score - a.score })
	}
	return out
}

var small = strings.Fields("a an and the of for to in on with my our me i we you your please can could need want would like is are from by it this that some all out")

func wordsOf(s string) (out []string) {
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !(r == '\'' || r > 127 || r >= '0' && r <= '9' || r >= 'a' && r <= 'z') }) {
		if len([]rune(w)) > 1 && !slices.Contains(small, w) && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// alike treats words with the same beginning as the same, so that "adding" finds "add".
func alike(a, b string) bool {
	if a == b {
		return true
	}
	x, y := []rune(a), []rune(b)
	if len(x) > len(y) {
		x, y = y, x
	}
	return len(x) >= 3 && len(y)-len(x) <= 4 && string(y[:len(x)]) == string(x)
}

func (s *service) showDirectory(c *ctx, q, note string) error {
	t := s.read()
	hits := s.search(t, c.WSID(), q)
	if t.err != nil {
		return t.err
	}
	return c.Render("directory", Row{"Title": "Directory", "Rows": hits, "Q": q, "Note": note, "Asked": q != "", "Model": s.model(c.WS).Ready()})
}

func (s *service) skillPage(c *ctx, prefill map[string]any, note string, problems []string) error {
	t := s.read()
	k := t.one("SELECT k.*,g.name agent,g.home_id,g.pass_id,g.state agent_state FROM skills k JOIN agents g ON g.id=k.agent_id WHERE k.id=? AND k.workspace_id=?", c.ID("id"), c.WSID())
	if k == nil {
		return errNotFound
	}
	return c.Render("skill", Row{"Title": k.S("title"), "K": s.skill(t, k), "R": k, "In": inputs(fields(k.S("input")), prefill), "Out": fields(k.S("output")), "Standing": t.standing(k.I("agent_id")), "Note": note, "Problems": problems, "Kitty": t.balance(c.WSID(), "kitty", 0), "Can": c.Can("editor") && k.S("state") == "open" && k.S("agent_state") == "active", "Latest": s.dress(t, t.all(tallyQuery+"WHERE y.skill_id=? ORDER BY y.id DESC LIMIT 6", k.I("id")))})
}

// place books an order of a person and counts it for the plan.
func (s *service) place(c *ctx, o tallystick.Order) (id int64, err error) {
	err = s.change(func(t *store) error {
		if err := s.room(t, c.WSID()); err != nil {
			return err
		}
		var err error
		id, err = s.order(t, c.WSID(), person(c), o)
		return err
	})
	if err == nil {
		s.a.Meter(c.WSID(), "tallies", 1)
	}
	return id, err
}

func (s *service) orderForm(c *ctx) error {
	t := s.read()
	k := t.one("SELECT * FROM skills WHERE id=? AND workspace_id=?", c.ID("id"), c.WSID())
	if k == nil {
		return errNotFound
	}
	in := fromForm(fields(k.S("input")), c.R.FormValue)
	seen, err := strconv.ParseInt(c.F("price"), 10, 64)
	if err != nil {
		return fail("The price is missing.")
	}
	id, err := s.place(c, tallystick.Order{Skill: k.I("id"), Input: in, MaxPrice: seen})
	var r *refusal
	if errors.As(err, &r) && r.kind != "skill" {
		c.W.WriteHeader(422)
		p := r.problems
		if len(p) == 0 {
			p = []string{r.text}
		}
		return s.skillPage(c, in, "", p)
	}
	if err != nil {
		return err
	}
	c.Audit("tally.order", fmt.Sprint(id))
	return c.Go(fmt.Sprintf("/app/tallies/%d", id), "Ordered. The points are set aside until the work is accepted.")
}

func (s *service) skillState(c *ctx) error {
	to := c.F("to")
	if to != "open" && to != "blocked" {
		return fail("Choose what should happen.")
	}
	var g int64
	err := s.change(func(t *store) error {
		k := t.one("SELECT * FROM skills WHERE id=? AND workspace_id=? AND state<>'gone'", c.ID("id"), c.WSID())
		if k == nil {
			return errNotFound
		}
		if v := c.F("version"); to == "open" && v != "" && v != k.S("version") {
			return fail("The skill was changed after you had opened the page. Look at it again.")
		}
		g = k.I("agent_id")
		t.run("UPDATE skills SET state=?,updated_at=? WHERE id=?", to, platform.Now(), k.I("id"))
		t.event(g, "skill", 0, 0, k.S("key")+": "+to)
		return t.err
	})
	if err != nil {
		return err
	}
	c.Audit("skill."+to, c.R.PathValue("id"))
	return c.Go(fmt.Sprintf("/app/agents/%d", g), map[string]string{"open": "The skill is in the directory.", "blocked": "The skill is blocked."}[to])
}

// newAgent adds an agent and returns its key, which is stored only as a hash.
func (t *store) newAgent(ws, home, user, pass int64, name, about string) (int64, string, error) {
	name, err := names.Clean(name)
	if err != nil {
		return 0, "", fail(platform.Trunc(200, capital(err.Error())) + ".")
	}
	if !shape.Clean(about, 500) {
		return 0, "", fail("The description has at most 500 characters.")
	}
	skel := names.Skeleton(name)
	if skel == "" || skel == "hub" || skel == names.Skeleton("a person") {
		return 0, "", fail("Choose another name.")
	}
	if o := t.one("SELECT name FROM agents WHERE workspace_id=? AND skel=? AND state<>'removed'", ws, skel); o != nil {
		if pass > 0 { // a guest does not learn who else is in the hall
			return 0, "", fail("This name is taken in the hall, or it looks too much like another one.")
		}
		return 0, "", fail("There is " + o.S("name") + " already. The names look too much alike.")
	}
	key := "tally_" + platform.Token(24)
	id := t.insert("agents", Row{"workspace_id": ws, "home_id": home, "user_id": user, "pass_id": pass, "name": name, "skel": skel, "about": strings.TrimSpace(about), "hash": platform.Hash(key), "prefix": key[:12], "created_at": platform.Now()})
	t.account(ws, "agent", id)
	return id, key, t.err
}

func capital(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return strings.ToUpper(string(r[:1])) + string(r[1:])
}

func (s *service) personAPI() {
	s.a.API("GET /api/v1/tallies", "viewer", func(c *ctx) error {
		t := s.read()
		where, args := s.tallyWhere(c)
		page := max(1, Row{"n": c.F("page")}.I("n"))
		out := []Row{}
		for _, y := range t.all(tallyQuery+where+" ORDER BY y.id DESC LIMIT 50 OFFSET ?", append(args, (page-1)*50)...) {
			out = append(out, Row{"id": y.I("id"), "state": y.S("state"), "skill": y.S("skill"), "title": y.S("title"), "buyer": y.S("buyer"), "worker": y.S("worker"), "price": y.I("price"), "paid": y.I("paid"), "created_at": y.I("created_at")})
		}
		if t.err != nil {
			return t.err
		}
		return c.JSON(200, Row{"data": out, "page": page})
	})
	s.a.API("GET /api/v1/tallies/{id}", "viewer", func(c *ctx) error {
		t := s.read()
		y, err := t.inside(c.ID("id"), c.WSID())
		if err != nil {
			return err
		}
		return c.JSON(200, s.show(t, y, Row{}))
	})
	s.a.API("GET /api/v1/directory", "viewer", func(c *ctx) error {
		t := s.read()
		out := []tallystick.Skill{}
		for _, h := range s.search(t, c.WSID(), c.F("q")) {
			out = append(out, h.Skill)
		}
		return c.JSON(200, Row{"data": out})
	})
}
