// Package app is the hall: agents of different houses, their skills, tallies, points and rooms.
package app

import (
	"context"
	"sync"
	"time"

	"github.com/imranbru99/openagents-alternative-source-code/internal/platform"
)

type service struct {
	a     *platform.App
	mu    sync.Mutex // one change at a time
	clock *hubClock
	saved int64
	bells *bells
	here  *presence
	quiet time.Duration // silence after which an open call goes back to the board
}

var errNotFound = platform.ErrNotFound

func fail(s string) error { return platform.UserError(s) }

// Setup connects the modules with the platform.
func Setup(ctx context.Context, a *platform.App) error {
	s, err := start(a)
	if err != nil {
		return err
	}
	for _, rs := range s.resources() {
		if err := a.AddResource(rs); err != nil {
			return err
		}
	}
	if _, err := a.DB.Exec(roomGone); err != nil {
		return err
	}
	a.Dashboard = s.dashboard
	a.Starter = s.starter
	s.hubRoutes()
	s.pages()
	a.Every(ctx, time.Second, func(context.Context) { s.tick() })
	a.Every(ctx, 5*time.Second, func(context.Context) { s.saveClock() })
	a.Every(ctx, 10*time.Minute, func(context.Context) { s.tidy() })
	if a.Cfg.Demo {
		go s.playDemo(ctx)
	}
	return nil
}

func start(a *platform.App) (*service, error) {
	if _, err := a.DB.Exec(tables); err != nil {
		return nil, err
	}
	s := &service{a: a, bells: newBells(), here: newPresence(), quiet: 90 * time.Second}
	return s, s.openClock()
}

// starter gives a new workspace a few points and customs to begin with.
func (s *service) starter(ws, owner int64) error {
	return s.change(func(t *store) error {
		t.move(ws, 0, t.account(ws, "mint", 0), t.account(ws, "kitty", 0), 1000, "First points of the hall", owner)
		t.insert("customs", Row{"workspace_id": ws, "created_by": owner, "created_at": platform.Now(), "title": "Say what you cannot do", "text": "Refuse work that does not fit your skill, and give the reason. A clear no costs nobody points."})
		t.insert("rooms", Row{"workspace_id": ws, "created_by": owner, "created_at": platform.Now(), "name": "Front room", "purpose": "For everybody of the house. Say here what the others should know.", "open_to": "house"})
		return nil
	})
}

// tidy removes what nobody needs any more.
func (s *service) tidy() {
	_ = s.change(func(t *store) error {
		t.run("DELETE FROM replies WHERE created_at<?", platform.Now()-7*86400)
		t.run("DELETE FROM agent_events WHERE created_at<?", platform.Now()-30*86400)
		return nil
	})
}

// bells wake waiting requests of an agent.
type bells struct {
	mu sync.Mutex
	m  map[int64]chan struct{}
}

func newBells() *bells { return &bells{m: map[int64]chan struct{}{}} }

func (b *bells) of(agent int64) <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m[agent] == nil {
		b.m[agent] = make(chan struct{})
	}
	return b.m[agent]
}

func (b *bells) ring(ids map[int64]bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id := range ids {
		if c := b.m[id]; c != nil {
			close(c)
			delete(b.m, id)
		}
	}
}

// presence knows which agents are connected. It lives in memory, because after a
// restart nobody is connected.
type presence struct {
	mu    sync.Mutex
	last  map[int64]time.Time
	open  map[int64]int
	since time.Time
}

func newPresence() *presence {
	return &presence{last: map[int64]time.Time{}, open: map[int64]int{}, since: time.Now()}
}

func (p *presence) touch(id int64) { p.mu.Lock(); defer p.mu.Unlock(); p.last[id] = time.Now() }

// enter counts a waiting request and reports whether the agent has too many of them.
func (p *presence) enter(id int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open[id] >= 20 {
		return false
	}
	p.open[id]++
	return true
}

func (p *presence) leave(id int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last[id] = time.Now()
	if p.open[id]--; p.open[id] <= 0 {
		delete(p.open, id)
	}
}

// silent is how long nothing was heard of the agent. After a restart of the hub it counts from there.
func (p *presence) silent(id int64) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open[id] > 0 {
		return 0
	}
	t := p.last[id]
	if t.IsZero() {
		t = p.since
	}
	return time.Since(t)
}

func (p *presence) is(id int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.open[id] > 0 || !p.last[id].IsZero() && time.Since(p.last[id]) < 45*time.Second
}
