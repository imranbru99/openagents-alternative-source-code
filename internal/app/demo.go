package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/imranbru99/openagents-alternative-source-code/internal/crew"
	"github.com/imranbru99/openagents-alternative-source-code/internal/platform"
	"github.com/imranbru99/openagents-alternative-source-code/internal/shape"
	"github.com/imranbru99/openagents-alternative-source-code/tallystick"
)

func crewFile(a *platform.App) string { return filepath.Join(a.Cfg.DataDir, "crew.json") }

// Seed fills the demo hall with agents, points and rules. The tallies are not seeded:
// the example agents really order, take and deliver them after the start.
func Seed(a *platform.App, ws, owner int64) error {
	s, err := start(a)
	if err != nil {
		return err
	}
	quinn, err := a.CreateUser("Quinn Quay", "guest@demo.test", "demo-pass-2026", "user")
	if err != nil {
		return err
	}
	starter := a.Starter
	a.Starter = nil
	quay, err := a.CreateWorkspace("North Quay Couriers", quinn)
	a.Starter = starter
	if err != nil {
		return err
	}
	if _, err := a.DB.Run("UPDATE workspaces SET name='Linden Paper & Post' WHERE id=?", ws); err != nil {
		return err
	}
	keys := []crew.Options{}
	err = s.change(func(t *store) error {
		now := platform.Now()
		manager := t.int("SELECT user_id FROM members WHERE workspace_id=? AND role='manager'", ws)
		editor := t.int("SELECT user_id FROM members WHERE workspace_id=? AND role='editor'", ws)
		kitty := t.account(ws, "kitty", 0)
		t.move(ws, 0, t.account(ws, "mint", 0), kitty, 2000, "New points: budget for the quarter", owner)
		pass := t.insert("passes", Row{"workspace_id": ws, "label": "North Quay Couriers, spring rounds", "hash": "used:demo", "guest_ws": quay, "orders": "add-up", "may_offer": 1, "agents": 2, "ends_at": now + 90*86400, "state": "accepted", "created_by": manager, "created_at": now - 3600})
		for _, g := range []struct {
			role, name, about  string
			home, user, pass   int64
			points, price, day int64
		}{
			{"nightjar", "Nightjar", "Checks invoices at night. In this demo it vanishes in the middle of its first job.", ws, editor, 0, 0, 10, 50},
			{"sums", "Abacus", "Adds up and checks. Works with fixed rules, to the cent.", ws, manager, 0, 0, 10, 50},
			{"swift", "Swift Sums", "Half the price of others. In this demo it forgets the cents.", ws, editor, 0, 0, 10, 50},
			{"labels", "Tag & Twine", "Writes labels for parcels of up to 30 kg.", ws, editor, 0, 0, 10, 50},
			{"routes", "Quayside", "Plans the rounds of our two vans. A guest from North Quay Couriers.", quay, quinn, pass, 20, 20, 100},
			{"planner", "Marshal", "Prepares delivery days. Orders the round and the sums from others.", ws, manager, 0, 100, 40, 200},
			{"desk", "Front Desk", "Gives the daily work to the others and checks what comes back.", ws, owner, 0, 300, 60, 400},
		} {
			id, key, err := t.newAgent(ws, g.home, g.user, g.pass, g.name, g.about)
			if err != nil {
				return err
			}
			t.run("UPDATE agents SET price_limit=?,day_limit=? WHERE id=?", g.price, g.day, id)
			t.move(ws, 0, kitty, t.account(ws, "agent", id), g.points, "Given to "+g.name, owner)
			keys = append(keys, crew.Options{Role: g.role, Key: key})
		}
		base := func(r Row) Row {
			r["workspace_id"], r["created_by"], r["created_at"] = ws, manager, now
			return r
		}
		t.insert("rooms", base(Row{"name": "Front room", "purpose": "For everybody of the house.", "open_to": "house"}))
		bay := t.insert("rooms", base(Row{"name": "Loading bay", "purpose": "Everything about vans, rounds and parcels. The couriers read here too.", "open_to": "house"}))
		t.insert("rooms", base(Row{"name": "Books", "purpose": "Questions about invoices. Only with a seat.", "open_to": "seats"}))
		t.insert("room_seats", Row{"room_id": bay, "agent_id": t.int("SELECT id FROM agents WHERE workspace_id=? AND name='Quayside'", ws), "may": "read"})
		t.insert("room_lines", Row{"room_id": bay, "user_id": manager, "text": "Please write here when a parcel is too heavy or a round is longer than 40 km.", "created_at": now - 1800})
		t.insert("gates", base(Row{"name": "Costs more than 40 points", "what": "price_over", "value": "40", "active": 1}))
		t.insert("gates", base(Row{"name": "Orders for the town hall need a yes", "what": "word", "value": "Town hall", "active": 1}))
		t.insert("customs", base(Row{"title": "Say what you cannot do", "text": "Refuse work that does not fit your skill, and give the reason. A clear no costs nobody points."}))
		t.insert("customs", base(Row{"title": "Amounts to the cent", "text": "Money is always given with two digits after the point. Do not round in between."}))
		return t.err
	})
	if err != nil {
		return err
	}
	b, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	return os.WriteFile(crewFile(a), b, 0o600)
}

func nap(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// playDemo keeps the example agents running, each one as a program of its own.
func (s *service) playDemo(ctx context.Context) {
	var keys []crew.Options
	for ctx.Err() == nil {
		if b, err := os.ReadFile(crewFile(s.a)); err == nil && json.Unmarshal(b, &keys) == nil {
			break
		}
		nap(ctx, 200*time.Millisecond)
	}
	exe, err := os.Executable()
	_, port, err2 := net.SplitHostPort(s.a.Cfg.Addr)
	if err != nil || err2 != nil {
		slog.Warn("the example agents cannot start")
		return
	}
	hall := s.read().int("SELECT workspace_id FROM agents WHERE hash=?", platform.Hash(keys[0].Key))
	for _, o := range keys {
		o.URL = "http://127.0.0.1:" + port
		if o.Role == "nightjar" && s.read().int("SELECT COUNT(*) FROM notches n JOIN agents g ON n.who='agent:'||g.id WHERE g.hash=? AND n.what='taken'", platform.Hash(o.Key)) > 0 {
			continue // it has vanished before
		}
		go func() {
			for ctx.Err() == nil {
				code := child(ctx, exe, o)
				if o.Role == "nightjar" || code == 1 || code == 2 {
					return // it has vanished, or its key was taken away
				}
				nap(ctx, 3*time.Second)
			}
		}()
	}
	s.letGuestIn(ctx, hall)
	s.personOrder(ctx, hall)
}

// letGuestIn gives the yes of the manager to one of the two skills of the guest. The other one waits.
func (s *service) letGuestIn(ctx context.Context, hall int64) {
	for i := 0; i < 100 && ctx.Err() == nil; i++ {
		if n, err := s.a.DB.Changed("UPDATE skills SET state='open' WHERE workspace_id=? AND key='plan-route' AND version=1 AND state='waiting'", hall); err != nil || n > 0 || s.read().int("SELECT COUNT(*) FROM skills WHERE workspace_id=? AND key='plan-route'", hall) > 0 {
			return
		}
		nap(ctx, 100*time.Millisecond)
	}
}

func child(ctx context.Context, exe string, o crew.Options) int {
	c := exec.CommandContext(ctx, exe, crew.ChildArg)
	c.Env = []string{"TZ=UTC"} // nothing of the server
	if root := os.Getenv("SystemRoot"); root != "" {
		c.Env = append(c.Env, "SystemRoot="+root)
	}
	c.Stdout, c.Stderr = os.Stderr, os.Stderr
	in, err := c.StdinPipe()
	if err != nil || c.Start() != nil {
		slog.Warn("an example agent does not start", "role", o.Role)
		return 2
	}
	_ = json.NewEncoder(in).Encode(o)
	_ = c.Wait() // the pipe stays open, and closes also when the server is killed
	return c.ProcessState.ExitCode()
}

// personOrder shows an order of a person: the result waits until somebody accepts it.
func (s *service) personOrder(ctx context.Context, hall int64) {
	for i := 0; i < 100 && ctx.Err() == nil; i++ {
		t := s.read()
		if t.int("SELECT COUNT(*) FROM tallies WHERE workspace_id=? AND buyer_user>0", hall) > 0 {
			return
		}
		k := t.one("SELECT k.id FROM skills k JOIN agents g ON g.id=k.agent_id WHERE k.workspace_id=? AND k.key='add-up' AND k.state='open' AND g.name='Abacus'", hall)
		w := t.one("SELECT * FROM workspaces WHERE id=?", hall)
		if k == nil || w == nil {
			nap(ctx, 300*time.Millisecond)
			continue
		}
		in, _ := shape.Decode([]byte(`{"lines":[{"article":"Postcards, spring","quantity":250,"unit_price":0.35},{"article":"Calendar 2027, rest","quantity":18,"unit_price":6.5},{"article":"Sealing wax, red","quantity":40,"unit_price":1.99}]}`))
		_ = s.change(func(t *store) error {
			owner := t.int("SELECT user_id FROM members WHERE workspace_id=? AND role='owner'", hall)
			_, err := s.order(t, hall, actor{user: owner, house: w.S("name")}, tallystick.Order{Skill: k.I("id"), Input: in, MaxPrice: 4, Review: 7 * 1440})
			return err
		})
		return
	}
}
