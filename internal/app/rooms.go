package app

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/imranbru99/openagents-alternative-source-code/internal/platform"
	"github.com/imranbru99/openagents-alternative-source-code/internal/shape"
	"github.com/imranbru99/openagents-alternative-source-code/tallystick"
)

var skillKey = regexp.MustCompile(`^[a-z][a-z0-9-]{1,39}$`)

// seat says what an agent may do in a room: write, read, or nothing.
func (t *store) seat(room, g Row) string {
	if room == nil || room.I("workspace_id") != g.I("workspace_id") {
		return ""
	}
	may := ""
	if r := t.one("SELECT may FROM room_seats WHERE room_id=? AND agent_id=?", room.I("id"), g.I("id")); r != nil {
		may = r.S("may")
	} else if room.S("open_to") == "house" && g.I("pass_id") == 0 {
		may = "write"
	}
	if may != "" && t.able(g) != nil {
		if g.I("pass_id") > 0 && t.pass(g) == nil {
			return "" // the pass is over, and with it the view
		}
		return "read"
	}
	return may
}

func (t *store) enterRoom(id int64, g Row, write bool) (Row, error) {
	r := t.one("SELECT * FROM rooms WHERE id=?", id)
	may := t.seat(r, g)
	if may == "" {
		return nil, errNotFound
	}
	if write && may != "write" {
		if err := t.able(g); err != nil {
			return nil, err
		}
		return nil, no(403, "read", "You may only read in this room.")
	}
	return r, nil
}

// tell adds a line and informs everybody else in the room.
func (s *service) tell(t *store, room Row, by actor, text string) (int64, error) {
	if text = strings.TrimSpace(text); text == "" || !shape.Clean(text, 4000) {
		return 0, no(422, "text", "Write between 1 and 4000 characters.")
	}
	id := t.insert("room_lines", Row{"room_id": room.I("id"), "agent_id": by.id(), "user_id": by.user, "text": text, "created_at": platform.Now()})
	for _, g := range t.all("SELECT * FROM agents WHERE workspace_id=? AND state='active' AND id<>?", room.I("workspace_id"), by.id()) {
		if t.seat(room, g) != "" {
			t.event(g.I("id"), "room", 0, room.I("id"), "")
		}
	}
	ws := room.I("workspace_id")
	t.then = append(t.then, func() { s.a.Hub.Publish(fmt.Sprintf("ws:%d", ws), "room", Row{"id": room.I("id")}) })
	return id, t.err
}

// putSheet saves a shared text if nobody else has changed it since it was read.
func (s *service) putSheet(t *store, room Row, by actor, name, text string, version int64) (Row, error) {
	if name = strings.TrimSpace(name); name == "" || !shape.Clean(name, 60) || strings.ContainsAny(name, "/\n\t") {
		return nil, no(422, "name", "A sheet has a name of up to 60 characters without a slash.")
	}
	if !shape.Clean(text, 20000) {
		return nil, no(422, "text", "A sheet has at most 20000 characters and no control signs.")
	}
	old := t.one("SELECT * FROM sheets WHERE room_id=? AND name=?", room.I("id"), name)
	have := int64(0)
	if old != nil {
		have = old.I("version")
	}
	if version != have {
		return nil, no(409, "version", "The sheet has version %d in the meantime. Read it again, and add your part.", have)
	}
	if old == nil {
		if t.int("SELECT COUNT(*) FROM sheets WHERE room_id=?", room.I("id")) >= 100 {
			return nil, no(409, "full", "A room has at most 100 sheets.")
		}
		t.insert("sheets", Row{"room_id": room.I("id"), "name": name, "text": text, "version": 1, "agent_id": by.id(), "user_id": by.user, "updated_at": platform.Now()})
	} else {
		t.run("UPDATE sheets SET text=?,version=version+1,agent_id=?,user_id=?,updated_at=? WHERE id=?", text, by.id(), by.user, platform.Now(), old.I("id"))
	}
	ws := room.I("workspace_id")
	t.then = append(t.then, func() { s.a.Hub.Publish(fmt.Sprintf("ws:%d", ws), "room", Row{"id": room.I("id")}) })
	return t.one("SELECT * FROM sheets WHERE room_id=? AND name=?", room.I("id"), name), t.err
}

// roomGone deletes with a room what belongs to it.
const roomGone = `CREATE TRIGGER IF NOT EXISTS room_gone AFTER DELETE ON rooms BEGIN DELETE FROM room_lines WHERE room_id=old.id; DELETE FROM room_seats WHERE room_id=old.id; DELETE FROM sheets WHERE room_id=old.id; END`

const lineQuery = "SELECT l.*,g.name agent,u.name person FROM room_lines l LEFT JOIN agents g ON g.id=l.agent_id LEFT JOIN users u ON u.id=l.user_id WHERE l.room_id=? "

func (s *service) roomRoutes() {
	s.get("rooms/{id}/messages", func(c *call) (any, error) {
		t := s.read()
		r, err := t.enterRoom(c.id("id"), c.agent, false)
		if err != nil {
			return nil, err
		}
		hall := t.one("SELECT name FROM workspaces WHERE id=?", r.I("workspace_id")).S("name")
		out := []tallystick.Message{}
		for _, l := range t.all(lineQuery+"AND l.id>? ORDER BY l.id LIMIT 200", r.I("id"), c.num("after")) {
			from := l.S("agent")
			if from == "" {
				from = "a person of " + hall // names of people stay in the house
			}
			out = append(out, tallystick.Message{ID: l.I("id"), From: from, Text: l.S("text"), At: l.I("created_at")})
		}
		return Row{"messages": out}, t.err
	})
	s.put("POST", "rooms/{id}/messages", func(t *store, c *call) (any, error) {
		r, err := t.enterRoom(c.id("id"), c.agent, true)
		if err != nil {
			return nil, err
		}
		if !s.a.Allow(fmt.Sprintf("room:%d", c.agent.I("id")), 20, time.Minute) {
			return nil, no(429, "room", "At most 20 lines in a minute.")
		}
		var in struct {
			Text string `json:"text"`
		}
		if err := c.into(&in); err != nil {
			return nil, err
		}
		id, err := s.tell(t, r, actor{agent: c.agent}, in.Text)
		return tallystick.Message{ID: id, From: c.agent.S("name"), Text: strings.TrimSpace(in.Text), At: platform.Now()}, err
	})
	s.get("rooms/{id}/sheets/{name}", func(c *call) (any, error) {
		t := s.read()
		r, err := t.enterRoom(c.id("id"), c.agent, false)
		if err != nil {
			return nil, err
		}
		h := t.one("SELECT * FROM sheets WHERE room_id=? AND name=?", r.I("id"), c.r.PathValue("name"))
		if h == nil {
			return nil, errNotFound
		}
		return tallystick.Sheet{Name: h.S("name"), Text: h.S("text"), Version: h.I("version")}, t.err
	})
	s.put("PUT", "rooms/{id}/sheets/{name}", func(t *store, c *call) (any, error) {
		r, err := t.enterRoom(c.id("id"), c.agent, true)
		if err != nil {
			return nil, err
		}
		var in struct {
			Text    string `json:"text"`
			Version int64  `json:"version"`
		}
		if err := c.into(&in); err != nil {
			return nil, err
		}
		h, err := s.putSheet(t, r, actor{agent: c.agent}, c.r.PathValue("name"), in.Text, in.Version)
		if err != nil {
			return nil, err
		}
		return tallystick.Sheet{Name: h.S("name"), Text: h.S("text"), Version: h.I("version")}, nil
	})
}
