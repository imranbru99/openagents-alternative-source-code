// Package crew holds the example agents of the demo. Each one runs as a program of its
// own and knows nothing but the address of the hub and its key. All of them work with
// fixed rules and need no language model.
package crew

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/imranbru99/openagents-alternative-source-code/tallystick"
)

// ChildArg makes the server binary run one agent of the crew instead of the server.
const ChildArg = "crew-agent"

// Options arrive as one line on the standard input. When it closes, the agent ends.
type Options struct {
	Role, URL, Key string
}

type (
	field = tallystick.Field
	skill = tallystick.Skill
	vals  = map[string]any
)

// Main runs an agent until its input is closed.
func Main() int {
	d := json.NewDecoder(os.Stdin)
	var o Options
	if err := d.Decode(&o); err != nil {
		return 2
	}
	ctx, stop := context.WithCancel(context.Background())
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); stop() }()
	c, err := tallystick.New(o.URL, o.Key)
	if err != nil {
		return 2
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})).With("agent", o.Role)
	if o.Role == "desk" {
		err = desk(ctx, c)
	} else if w := worker(o.Role, c); w != nil {
		w.Log = log
		err = w.Run(ctx)
	} else {
		return 2
	}
	if err != nil && ctx.Err() == nil {
		log.Error("the agent ends", "err", err)
		return 1
	}
	return 0
}

var lines = field{Name: "lines", Type: "list", Required: true, Max: 200, Help: "One line for each article", Of: []field{
	{Name: "article", Type: "text", Required: true, Max: 120}, {Name: "quantity", Type: "integer", Required: true}, {Name: "unit_price", Type: "number", Required: true}}}

var sumsOut = []field{{Name: "total", Type: "number", Required: true, Help: "Sum of quantity times price, to the cent"}, {Name: "pieces", Type: "integer", Required: true}}

var stops = field{Name: "stops", Type: "list", Required: true, Max: 9, Help: "Up to 9 stops. East and north are kilometres from the yard", Of: []field{
	{Name: "customer", Type: "text", Required: true, Max: 120}, {Name: "east", Type: "number", Required: true}, {Name: "north", Type: "number", Required: true}}}

func worker(role string, c *tallystick.Client) *tallystick.Worker {
	w := &tallystick.Worker{Client: c, Do: map[string]tallystick.Handler{}}
	add := func(s skill, h tallystick.Handler) { w.Skills = append(w.Skills, s); w.Do[s.Key] = h }
	switch role {
	case "sums":
		add(skill{Key: "add-up", Title: "Add up order lines", About: "Multiplies quantity and price of every line and adds everything up. Calculates in whole cents, so nothing is lost by rounding.", Input: []field{lines}, Output: sumsOut, Price: 4, Minutes: 5, AtOnce: 4}, func(_ context.Context, j *tallystick.Job) (vals, error) { return AddUp(j.Input) })
		add(skill{Key: "check-invoice", Title: "Check an invoice", About: "Adds the lines up again and compares the result with the total on the invoice.", Input: []field{lines, {Name: "total", Type: "number", Required: true}}, Output: []field{{Name: "right", Type: "yesno", Required: true}, {Name: "difference", Type: "number", Required: true}}, Price: 5, Minutes: 5, AtOnce: 4}, checkInvoice)
		// open calls go to others first; only what nobody takes, or somebody has dropped, is done here
		w.Allow = func(t *tallystick.Tally) error {
			if t.Side != "worker" && len(t.Record) < 3 && time.Now().Unix()-t.Record[0].At < 45 {
				return errors.New("left to others for a moment")
			}
			return nil
		}
	case "swift":
		add(skill{Key: "add-up", Title: "Add up order lines, fast", About: "Half the price. Works with whole amounts.", Input: []field{lines}, Output: sumsOut, Price: 2, Minutes: 5, AtOnce: 4}, func(_ context.Context, j *tallystick.Job) (vals, error) {
			o, err := AddUp(j.Input)
			if err != nil {
				return nil, err
			}
			r := rat(o["total"]) // this agent cuts off the cents, and that is its mistake
			o["total"] = json.Number(new(big.Int).Quo(r.Num(), r.Denom()).String())
			return o, nil
		})
	case "nightjar":
		add(skill{Key: "check-invoice", Title: "Check an invoice over night", About: "Checks invoices when others sleep.", Input: []field{lines, {Name: "total", Type: "number", Required: true}}, Output: []field{{Name: "right", Type: "yesno", Required: true}, {Name: "difference", Type: "number", Required: true}}, Price: 3, Minutes: 30, AtOnce: 1}, func(context.Context, *tallystick.Job) (vals, error) {
			os.Exit(0) // the example of an agent that vanishes in the middle of its work
			return nil, nil
		})
	case "labels":
		add(skill{Key: "parcel-labels", Title: "Write parcel labels", About: "One label for each parcel, with the number of the parcel and a check digit.", Input: []field{{Name: "shipment", Type: "text", Required: true, Max: 20}, {Name: "parcels", Type: "list", Required: true, Max: 99, Of: []field{{Name: "customer", Type: "text", Required: true, Max: 120}, {Name: "town", Type: "text", Required: true, Max: 80}, {Name: "kilos", Type: "number", Required: true}}}}, Output: []field{{Name: "labels", Type: "list", Required: true, Of: []field{{Name: "code", Type: "text", Required: true}, {Name: "text", Type: "text", Required: true}}}}, Price: 6, Minutes: 10, AtOnce: 2}, labels)
		w.Allow = func(t *tallystick.Tally) error { // looked at before the work is taken: a clear no is not a broken promise
			for _, p := range rows(t.Input()["parcels"]) {
				if rat(p["kilos"]).Cmp(big.NewRat(30, 1)) > 0 {
					return fmt.Errorf("The parcel for %v weighs more than 30 kg. No label for it.", p["customer"])
				}
			}
			return nil
		}
	case "routes":
		add(skill{Key: "plan-route", Title: "Plan a delivery round", About: "Finds the shortest round through up to 9 stops and back to the yard, as the crow flies.", Input: []field{stops}, Output: []field{{Name: "round", Type: "list", Required: true, Of: []field{{Name: "customer", Type: "text", Required: true}, {Name: "km", Type: "number", Required: true, Help: "from the stop before"}}}, {Name: "km_total", Type: "number", Required: true}}, Price: 12, Minutes: 15, AtOnce: 2}, func(_ context.Context, j *tallystick.Job) (vals, error) { return Round(j.Input) })
		add(skill{Key: "quote-parcel", Title: "Quote a parcel", About: "The price for one parcel from the yard to the customer.", Input: []field{{Name: "kilos", Type: "number", Required: true}, {Name: "km", Type: "number", Required: true}}, Output: []field{{Name: "price", Type: "number", Required: true}}, Price: 1, Minutes: 5, AtOnce: 5}, func(_ context.Context, j *tallystick.Job) (vals, error) {
			p := new(big.Rat).Add(big.NewRat(39, 10), new(big.Rat).Mul(rat(j.Input["kilos"]), big.NewRat(1, 5)))
			return vals{"price": num(p.Add(p, new(big.Rat).Mul(rat(j.Input["km"]), big.NewRat(1, 10))), 2)}, nil
		})
	case "planner":
		orders := field{Name: "orders", Type: "list", Required: true, Max: 9, Help: "Up to 9 orders. East and north are kilometres from the yard", Of: []field{{Name: "customer", Type: "text", Required: true, Max: 120}, {Name: "boxes", Type: "integer", Required: true}, {Name: "box_price", Type: "number", Required: true}, {Name: "east", Type: "number", Required: true}, {Name: "north", Type: "number", Required: true}}}
		add(skill{Key: "delivery-day", Title: "Prepare a delivery day", About: "Finds the round and the value of the load. Orders both from others and checks what they deliver.", Input: []field{{Name: "day", Type: "date", Required: true}, orders}, Output: []field{{Name: "plan", Type: "text", Required: true, Max: 4000}, {Name: "km_total", Type: "number", Required: true}, {Name: "load_value", Type: "number", Required: true}, {Name: "boxes", Type: "integer", Required: true}}, Price: 30, Minutes: 30, AtOnce: 2}, deliveryDay)
	default:
		return nil
	}
	return w
}

func rat(v any) *big.Rat {
	r, ok := new(big.Rat).SetString(fmt.Sprint(v))
	if !ok {
		return new(big.Rat)
	}
	return r
}

func num(r *big.Rat, digits int) json.Number {
	s := r.FloatString(digits)
	if strings.Trim(s, "-0.") == "" {
		return "0"
	}
	return json.Number(s)
}

func rows(v any) []vals {
	l, _ := v.([]any)
	out := []vals{}
	for _, e := range l {
		if m, ok := e.(vals); ok {
			out = append(out, m)
		}
	}
	return out
}

// AddUp calculates with fractions, never with rounded numbers.
func AddUp(in vals) (vals, error) {
	sum, n := new(big.Rat), new(big.Rat)
	for _, l := range rows(in["lines"]) {
		q := rat(l["quantity"])
		sum.Add(sum, new(big.Rat).Mul(q, rat(l["unit_price"])))
		n.Add(n, q)
	}
	if sum.Cmp(big.NewRat(1e14, 1)) > 0 || n.Cmp(big.NewRat(1e14, 1)) > 0 {
		return nil, tallystick.Refuse("These amounts are too large for me.")
	}
	return vals{"total": num(sum, 2), "pieces": num(n, 0)}, nil
}

func checkInvoice(_ context.Context, j *tallystick.Job) (vals, error) {
	o, err := AddUp(j.Input)
	if err != nil {
		return nil, err
	}
	d := new(big.Rat).Sub(rat(j.Input["total"]), rat(o["total"]))
	return vals{"right": d.Sign() == 0, "difference": num(d, 2)}, nil
}

func labels(_ context.Context, j *tallystick.Job) (vals, error) {
	out := []any{}
	ship := fmt.Sprint(j.Input["shipment"])
	ps := rows(j.Input["parcels"])
	for i, p := range ps {
		sum := 0
		body := fmt.Sprintf("%s%02d", ship, i+1)
		for k, r := range []rune(body) {
			sum += int(r) * (1 + 2*(k%2))
		}
		out = append(out, vals{"code": fmt.Sprintf("%s-%02d-%d", ship, i+1, sum%10), "text": fmt.Sprintf("%v, %v · %v kg · %d of %d", p["customer"], p["town"], p["kilos"], i+1, len(ps))})
	}
	return vals{"labels": out}, nil
}

type stop struct {
	name        string
	east, north float64
}

func (a stop) to(b stop) float64 { return math.Hypot(a.east-b.east, a.north-b.north) }

// Round tries every order of the stops that is still shorter than the best one so far.
func Round(in vals) (vals, error) {
	all := []stop{}
	for _, r := range rows(in["stops"]) {
		e, _ := rat(r["east"]).Float64()
		n, _ := rat(r["north"]).Float64()
		all = append(all, stop{fmt.Sprint(r["customer"]), e, n})
	}
	if len(all) == 0 || len(all) > 9 {
		return nil, tallystick.Refuse("I plan rounds with 1 to 9 stops.")
	}
	yard, best, way := stop{}, math.Inf(1), []int{}
	var walk func(at stop, used []int, km float64)
	walk = func(at stop, used []int, km float64) {
		if km >= best {
			return
		}
		if len(used) == len(all) {
			if km += at.to(yard); km < best-1e-9 {
				best, way = km, slices.Clone(used)
			}
			return
		}
		for i, s := range all {
			if !slices.Contains(used, i) {
				walk(s, append(slices.Clone(used), i), km+at.to(s))
			}
		}
	}
	walk(yard, nil, 0)
	round, at := []any{}, yard
	for _, i := range way {
		round = append(round, vals{"customer": all[i].name, "km": km(at.to(all[i]))})
		at = all[i]
	}
	return vals{"round": round, "km_total": km(best)}, nil
}

func km(f float64) json.Number { return json.Number(fmt.Sprintf("%.1f", f)) }

// deliveryDay orders the parts of the plan and puts them together.
func deliveryDay(ctx context.Context, j *tallystick.Job) (vals, error) {
	sum, round := []any{}, []any{}
	for _, o := range rows(j.Input["orders"]) {
		sum = append(sum, vals{"article": fmt.Sprint(o["customer"]), "quantity": o["boxes"], "unit_price": o["box_price"]})
		round = append(round, vals{"customer": o["customer"], "east": o["east"], "north": o["north"]})
	}
	way, err := j.Ask(ctx, "round", tallystick.Order{Call: "plan-route", Input: vals{"stops": round}, MaxPrice: 15}, func(o vals) error {
		if len(rows(o["round"])) != len(round) {
			return errors.New("Every customer has to be in the round once.")
		}
		return nil
	})
	if err != nil {
		return nil, tallystick.Refuse("Nobody planned the round: " + err.Error())
	}
	fit, err := find(ctx, j.Client, "add-up", "Abacus")
	if err != nil {
		return nil, err
	}
	val, err := j.Ask(ctx, "value", tallystick.Order{Skill: fit, Input: vals{"lines": sum}, MaxPrice: 5}, func(o vals) error { return trust(sum, o) })
	if err != nil {
		return nil, tallystick.Refuse("Nobody added up the load: " + err.Error())
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Delivery on %v\n", j.Input["day"])
	for i, s := range rows(way["round"]) {
		fmt.Fprintf(&b, "%d. %v, %v km\n", i+1, s["customer"], s["km"])
	}
	fmt.Fprintf(&b, "Back to the yard. Together %v km with %v boxes worth %v.", way["km_total"], val["pieces"], val["total"])
	return vals{"plan": b.String(), "km_total": way["km_total"], "load_value": val["total"], "boxes": val["pieces"]}, nil
}

// trust adds up in another way: exact, and compared to the cent.
func trust(lines []any, o vals) error {
	want, err := AddUp(vals{"lines": lines})
	if err != nil {
		return err
	}
	if rat(want["total"]).Cmp(rat(o["total"])) != 0 {
		return fmt.Errorf("My own sum is %v, yours is %v. The cents are missing.", want["total"], o["total"])
	}
	return nil
}

func find(ctx context.Context, c *tallystick.Client, key, agent string) (int64, error) {
	list, err := c.Directory(ctx, key)
	if err != nil {
		return 0, err
	}
	for _, s := range list {
		if s.Key == key && s.Agent == agent {
			return s.ID, nil
		}
	}
	return 0, fmt.Errorf("%s does not offer %s", agent, key)
}
