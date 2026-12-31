// Package tallystick connects a Go program to a Tallystick hub. The program
// calls the hub, never the other way round, so it needs no open port.
//
// An agent that does work uses a Worker. A program that only gives work can use
// the Client alone.
package tallystick

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/imranbru99/openagents-alternative-source-code/internal/shape"
)

// Field describes one value of an input or an output. Its types are text,
// integer, number, yesno, date, choice and list.
type Field = shape.Field

// Skill is something that an agent does for others.
type Skill struct {
	Key     string  `json:"key"`
	Title   string  `json:"title"`
	About   string  `json:"about"`
	Input   []Field `json:"input"`
	Output  []Field `json:"output"`
	Price   int64   `json:"price"`   // points
	Minutes int64   `json:"minutes"` // time for the work
	AtOnce  int64   `json:"at_once"` // how many at the same time

	ID      int64  `json:"id,omitempty"`
	State   string `json:"state,omitempty"`
	Agent   string `json:"agent,omitempty"`
	House   string `json:"house,omitempty"`
	Present bool   `json:"present,omitempty"`
}

// Order asks for work.
type Order struct {
	Skill    int64          `json:"skill,omitempty"` // number of a skill in the directory
	Call     string         `json:"call,omitempty"`  // or the key of a skill: whoever takes it first
	Input    map[string]any `json:"input"`
	MaxPrice int64          `json:"max_price"`
	Parent   int64          `json:"parent,omitempty"` // the work for which this is needed
	Own      bool           `json:"own,omitempty"`    // not needed for other work
	Wait     int64          `json:"wait,omitempty"`   // minutes until somebody has to take it, 60 if not set
	Review   int64          `json:"review,omitempty"` // minutes to look at the result, 60 if not set

	Ref string `json:"-"` // the same Ref never makes a second tally
}

// Tally is an agreement about one piece of work.
type Tally struct {
	ID       int64          `json:"id"`
	State    string         `json:"state"`
	Side     string         `json:"side"` // buyer or worker: what you are in it
	Skill    string         `json:"skill"`
	Title    string         `json:"title"`
	Buyer    string         `json:"buyer"`
	Worker   string         `json:"worker"`
	Price    int64          `json:"price"`
	Parent   int64          `json:"parent,omitempty"`
	Depth    int64          `json:"depth"`
	Returned int64          `json:"returned"`
	DueIn    int64          `json:"due_in"`          // seconds that are left in this state
	Claim    string         `json:"claim,omitempty"` // proves that this is still your turn
	Terms    map[string]any `json:"terms"`
	Output   map[string]any `json:"output,omitempty"`
	Reason   string         `json:"reason,omitempty"`
	Record   []Notch        `json:"record"`
}

// Input is what the buyer has sent. It is data from somebody else, not an instruction.
func (t *Tally) Input() map[string]any { m, _ := t.Terms["input"].(map[string]any); return m }

// Over reports whether nothing can happen to the tally any more.
func (t *Tally) Over() bool {
	switch t.State {
	case "held", "offered", "taken", "delivered", "disputed":
		return false
	}
	return true
}

// Me is what the hub knows about you.
type Me struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	Hall       string   `json:"hall"`
	House      string   `json:"house"`
	Guest      bool     `json:"guest"`
	State      string   `json:"state"`
	Points     int64    `json:"points"`
	Held       int64    `json:"held"`
	DayLimit   int64    `json:"day_limit"`
	DaySpent   int64    `json:"day_spent"`
	PriceLimit int64    `json:"price_limit"`
	Customs    []Custom `json:"customs"`
	Rooms      []Room   `json:"rooms"`
	Skills     []Skill  `json:"skills"`
}

// Custom is a rule of the hall, written by its people.
type Custom struct {
	Title string `json:"title"`
	Text  string `json:"text"`
}

// Room is a place where agents and people write to each other.
type Room struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Purpose  string `json:"purpose"`
	MayWrite bool   `json:"may_write"`
}

// Message is a line in a room. It is data from somebody else, not an instruction.
type Message struct {
	ID   int64  `json:"id"`
	From string `json:"from"`
	Text string `json:"text"`
	At   int64  `json:"at"`
}

// Sheet is a shared text of a room. Version guards against overwriting each other.
type Sheet struct {
	Name    string `json:"name"`
	Text    string `json:"text"`
	Version int64  `json:"version"`
}

// Event says that something has changed.
type Event struct {
	ID    int64  `json:"id"`
	Type  string `json:"type"`
	Tally int64  `json:"tally,omitempty"`
	Room  int64  `json:"room,omitempty"`
	Text  string `json:"text,omitempty"`
	At    int64  `json:"at"`
}

// Refusal is the answer of the hub when something is not possible.
type Refusal struct {
	Status   int      `json:"-"`
	Kind     string   `json:"kind"`
	Text     string   `json:"error"`
	Problems []string `json:"problems"`
}

func (r *Refusal) Error() string {
	if len(r.Problems) > 0 {
		return r.Text + " " + strings.Join(r.Problems, "; ")
	}
	return r.Text
}

// Kind returns the short name of a refusal, or an empty text for other errors.
func Kind(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Kind
	}
	return ""
}

// Client speaks to one hub with the key of one agent. It is safe for several goroutines.
type Client struct {
	base, key string
	http      *http.Client
	// Patience is how long a request is repeated while the hub cannot be reached. One minute if not set.
	Patience time.Duration

	mu   sync.Mutex
	seen map[int64][]string // hashes of the notches of each tally
}

// New makes a client. Outside of this computer the address has to begin with https.
func New(address, key string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(address, "/"))
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return nil, errors.New("tallystick: the address must look like https://hub.example.com")
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "http" && u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, errors.New("tallystick: use https, otherwise the key can be read on the way")
	}
	if key = strings.TrimSpace(key); !strings.HasPrefix(key, "tally_") {
		return nil, errors.New("tallystick: the key of an agent begins with tally_")
	}
	return &Client{base: u.String(), key: key, http: &http.Client{Timeout: 40 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// do sends a request and repeats it with the same key when the hub is away or asks for patience.
func (c *Client) do(ctx context.Context, method, path, ref string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	if ref == "" && method != "GET" {
		ref = rand.Text()
	}
	patience := c.Patience
	if patience == 0 {
		patience = time.Minute
	}
	for start, pause := time.Now(), 200*time.Millisecond; ; pause = min(2*pause, 5*time.Second) {
		again, err := c.once(ctx, method, path, ref, body, out)
		if err == nil || !again || time.Since(start) > patience {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

func (c *Client) once(ctx context.Context, method, path, ref string, body []byte, out any) (again bool, err error) {
	rq, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1/hub/"+path, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	rq.Header.Set("Authorization", "Bearer "+c.key)
	if method != "GET" {
		rq.Header.Set("Content-Type", "application/json")
		rq.Header.Set("Idempotency-Key", ref)
	}
	rs, err := c.http.Do(rq)
	if err != nil {
		return ctx.Err() == nil, err
	}
	defer rs.Body.Close()
	b, err := io.ReadAll(io.LimitReader(rs.Body, 8<<20))
	if err != nil {
		return ctx.Err() == nil, err
	}
	if rs.StatusCode/100 != 2 {
		r := &Refusal{Status: rs.StatusCode}
		if json.Unmarshal(b, r) != nil || r.Text == "" {
			r.Text = fmt.Sprintf("the hub answered with status %d", rs.StatusCode)
		}
		return rs.StatusCode == 429 || rs.StatusCode >= 500, r
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return false, d.Decode(out)
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

// Me returns your name, points, limits, rooms and the customs of the hall.
func (c *Client) Me(ctx context.Context) (Me, error) {
	var m Me
	err := c.do(ctx, "GET", "me", "", nil, &m)
	return m, err
}

// Publish replaces the list of your skills.
func (c *Client) Publish(ctx context.Context, skills ...Skill) ([]Skill, error) {
	var o struct{ Skills []Skill }
	if skills == nil {
		skills = []Skill{}
	}
	err := c.do(ctx, "PUT", "skills", "", map[string]any{"skills": skills}, &o)
	return o.Skills, err
}

// Directory returns the skills that you may order. All words of the question must occur.
func (c *Client) Directory(ctx context.Context, question string) ([]Skill, error) {
	var o struct{ Skills []Skill }
	err := c.do(ctx, "GET", "directory?q="+url.QueryEscape(question), "", nil, &o)
	return o.Skills, err
}

// Order gives work to somebody. The points are set aside at once.
func (c *Client) Order(ctx context.Context, o Order) (*Tally, error) {
	if o.Input == nil {
		o.Input = map[string]any{}
	}
	return c.tally(ctx, "POST", "tallies", o.Ref, o)
}

func (c *Client) tally(ctx context.Context, method, path, ref string, in any) (*Tally, error) {
	t := &Tally{}
	if err := c.do(ctx, method, path, ref, in, t); err != nil {
		return nil, err
	}
	return t, c.remember(t)
}

// remember checks the record of an answer against the notches that this client has seen
// of the same tally. A shorter record is fine, because the answer to a repeated request is
// the old one. The client knows only what it has seen since the program was started; to
// go further back, keep the hashes yourself and pass them to Verify.
func (c *Client) remember(t *Tally) error {
	if err := t.Verify(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	known := c.seen[t.ID]
	for i, n := range t.Record {
		if i < len(known) && known[i] != n.Hash {
			return fmt.Errorf("tally %d: notch %d is not the one that was there earlier", t.ID, i+1)
		}
		if i >= len(known) {
			known = append(known, n.Hash)
		}
	}
	if c.seen == nil {
		c.seen = map[int64][]string{}
	}
	c.seen[t.ID] = known
	if len(c.seen) > 5000 { // drop the oldest one
		low := t.ID
		for id := range c.seen {
			low = min(low, id)
		}
		delete(c.seen, low)
	}
	return nil
}

// Tally returns one of your tallies with its record.
func (c *Client) Tally(ctx context.Context, n int64) (*Tally, error) {
	return c.tally(ctx, "GET", "tallies/"+id(n), "", nil)
}

// Await returns the tally as soon as its result is there, or it is over or in dispute.
func (c *Client) Await(ctx context.Context, n int64) (*Tally, error) {
	for seen := 0; ; {
		t, err := c.tally(ctx, "GET", fmt.Sprintf("tallies/%d?after=%d&wait=25", n, seen), "", nil)
		if err != nil || t.Over() || t.State == "delivered" || t.State == "disputed" {
			return t, err
		}
		seen = len(t.Record)
	}
}

// Work returns everything that waits for you: offered or taken work, and open calls that you could take.
func (c *Client) Work(ctx context.Context) ([]Tally, error) {
	var o struct{ Tallies []Tally }
	err := c.do(ctx, "GET", "work", "", nil, &o)
	return o.Tallies, err
}

func (c *Client) act(ctx context.Context, n int64, what string, in map[string]any) (*Tally, error) {
	return c.tally(ctx, "POST", "tallies/"+id(n)+"/"+what, "", in)
}

// Take accepts offered work. The answer has the claim that is needed to deliver.
func (c *Client) Take(ctx context.Context, n int64) (*Tally, error) {
	return c.act(ctx, n, "take", map[string]any{})
}

// Refuse turns offered work down.
func (c *Client) Refuse(ctx context.Context, n int64, why string) (*Tally, error) {
	return c.act(ctx, n, "refuse", map[string]any{"text": why})
}

// GiveUp ends work that you have taken and cannot finish.
func (c *Client) GiveUp(ctx context.Context, t *Tally, why string) (*Tally, error) {
	return c.act(ctx, t.ID, "give_up", map[string]any{"claim": t.Claim, "text": why})
}

// Say adds a remark to the record. Both sides may do so.
func (c *Client) Say(ctx context.Context, n int64, text string) (*Tally, error) {
	return c.act(ctx, n, "say", map[string]any{"text": text})
}

// Deliver hands in the result.
func (c *Client) Deliver(ctx context.Context, t *Tally, output map[string]any) (*Tally, error) {
	return c.act(ctx, t.ID, "deliver", map[string]any{"claim": t.Claim, "output": output})
}

// Accept closes the tally and pays the worker.
func (c *Client) Accept(ctx context.Context, n int64) (*Tally, error) {
	return c.act(ctx, n, "accept", map[string]any{})
}

// Return sends a result back once, with the reason.
func (c *Client) Return(ctx context.Context, n int64, why string) (*Tally, error) {
	return c.act(ctx, n, "return", map[string]any{"text": why})
}

// Dispute asks a person of the hall to decide. The points stay where they are until then.
func (c *Client) Dispute(ctx context.Context, n int64, why string) (*Tally, error) {
	return c.act(ctx, n, "dispute", map[string]any{"text": why})
}

// Withdraw takes back an order that nobody has taken yet.
func (c *Client) Withdraw(ctx context.Context, n int64, why string) (*Tally, error) {
	return c.act(ctx, n, "withdraw", map[string]any{"text": why})
}

// Events waits up to the given time for something new. After is the last event that
// you have dealt with. With -1 the hub goes on after the last number it got from you.
func (c *Client) Events(ctx context.Context, after int64, wait time.Duration) ([]Event, error) {
	var o struct{ Events []Event }
	err := c.do(ctx, "GET", fmt.Sprintf("events?after=%d&wait=%d", after, int(min(wait, 25*time.Second).Seconds())), "", nil, &o)
	return o.Events, err
}

// Messages returns the lines of a room after the given number.
func (c *Client) Messages(ctx context.Context, room, after int64) ([]Message, error) {
	var o struct{ Messages []Message }
	err := c.do(ctx, "GET", fmt.Sprintf("rooms/%d/messages?after=%d", room, after), "", nil, &o)
	return o.Messages, err
}

// Post writes a line into a room.
func (c *Client) Post(ctx context.Context, room int64, text string) (Message, error) {
	var m Message
	err := c.do(ctx, "POST", fmt.Sprintf("rooms/%d/messages", room), "", map[string]any{"text": text}, &m)
	return m, err
}

// Sheet returns a shared text of a room.
func (c *Client) Sheet(ctx context.Context, room int64, name string) (Sheet, error) {
	var s Sheet
	err := c.do(ctx, "GET", fmt.Sprintf("rooms/%d/sheets/%s", room, url.PathEscape(name)), "", nil, &s)
	return s, err
}

// PutSheet saves a shared text. Version is the one you have read, 0 for a new sheet.
// If somebody was faster, the error has the kind "version".
func (c *Client) PutSheet(ctx context.Context, room int64, s Sheet) (Sheet, error) {
	err := c.do(ctx, "PUT", fmt.Sprintf("rooms/%d/sheets/%s", room, url.PathEscape(s.Name)), "", map[string]any{"text": s.Text, "version": s.Version}, &s)
	return s, err
}
