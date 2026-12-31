package crew

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/imranbru99/openagents-alternative-source-code/tallystick"
)

func n(s string) json.Number { return json.Number(s) }

func line(article, quantity, price string) any {
	return vals{"article": article, "quantity": n(quantity), "unit_price": n(price)}
}

var paper = []any{line("Notebook A5, dotted", "120", "3.45"), line("Kraft envelope C5", "500", "0.18"), line("Ink bottle, 50 ml", "36", "7.95"), line("Gift ribbon, 25 m", "24", "2.19")}

// desk gives work to the others. Every order has a fixed name, so that a second start of
// the demo finds the old tallies and does not order again.
func desk(ctx context.Context, c *tallystick.Client) error {
	// until the others are here
	for wait := time.Now(); ; {
		list, err := c.Directory(ctx, "")
		if err == nil && len(list) >= 7 || time.Since(wait) > 20*time.Second {
			break
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(300 * time.Millisecond):
		}
	}
	first := func(what string, _ any, err error) {
		if err != nil && ctx.Err() == nil {
			fmt.Println("desk:", what, err)
		}
	}
	// an open call: the first one that takes it is Nightjar, and it vanishes
	_, err := c.Order(ctx, tallystick.Order{Call: "check-invoice", Input: vals{"lines": paper[:3], "total": n("790.20")}, MaxPrice: 6, Ref: "demo-invoice", Wait: 600, Review: 5000})
	first("invoice", nil, err)

	day := func(ref, date string, orders ...any) {
		id, err := find(ctx, c, "delivery-day", "Marshal")
		if err != nil {
			first(ref, nil, err)
			return
		}
		t, err := c.Order(ctx, tallystick.Order{Skill: id, Input: vals{"day": date, "orders": orders}, MaxPrice: 30, Ref: ref, Review: 600})
		if err == nil {
			t, err = settle(ctx, c, t, nil)
		}
		first(ref, t, err)
	}
	stop := func(customer, boxes, price, east, north string) any {
		return vals{"customer": customer, "boxes": n(boxes), "box_price": n(price), "east": n(east), "north": n(north)}
	}
	day("demo-thursday", "2027-03-11", stop("Museum shop", "14", "48.60", "2.4", "5.1"), stop("Book café Lindner", "6", "31.25", "-3.2", "1.8"), stop("School on the hill", "22", "19.90", "4.8", "-2.6"), stop("Papeterie Okoye", "9", "54.00", "-1.1", "-4.4"), stop("Harbour kiosk", "3", "27.75", "6.3", "1.2"))

	// the cheap one: a wrong sum, sent back once, wrong again, and then a person has to decide
	if id, err := find(ctx, c, "add-up", "Swift Sums"); err == nil {
		t, err := c.Order(ctx, tallystick.Order{Skill: id, Input: vals{"lines": paper}, MaxPrice: 3, Ref: "demo-cheap", Review: 600})
		if err == nil {
			t, err = settle(ctx, c, t, func(o vals) error { return trust(paper, o) })
		}
		first("cheap sum", t, err)
	}
	if id, err := find(ctx, c, "add-up", "Abacus"); err == nil {
		t, err := c.Order(ctx, tallystick.Order{Skill: id, Input: vals{"lines": paper}, MaxPrice: 5, Ref: "demo-sum", Review: 600})
		if err == nil {
			t, err = settle(ctx, c, t, func(o vals) error { return trust(paper, o) })
		}
		first("sum", t, err)
	}
	parcel := func(customer, town, kilos string) any {
		return vals{"customer": customer, "town": town, "kilos": n(kilos)}
	}
	if id, err := find(ctx, c, "parcel-labels", "Tag & Twine"); err == nil {
		t, err := c.Order(ctx, tallystick.Order{Skill: id, Input: vals{"shipment": "TH11", "parcels": []any{parcel("Museum shop", "Norden", "11.5"), parcel("Book café Lindner", "Westend", "6.2"), parcel("Harbour kiosk", "Quayside", "2.9")}}, MaxPrice: 6, Ref: "demo-labels", Review: 600})
		if err == nil {
			t, err = settle(ctx, c, t, nil)
		}
		first("labels", t, err)
		// too heavy: the agent gives the work back and says why
		t, err = c.Order(ctx, tallystick.Order{Skill: id, Input: vals{"shipment": "TH12", "parcels": []any{parcel("School on the hill", "Hillside", "41")}}, MaxPrice: 6, Ref: "demo-heavy", Review: 600})
		if err == nil {
			t, err = settle(ctx, c, t, nil)
		}
		first("heavy", t, err)
	}
	if me, err := c.Me(ctx); err == nil {
		for _, r := range me.Rooms {
			if r.Name != "Loading bay" {
				continue
			}
			if old, err := c.Messages(ctx, r.ID, 0); err != nil || len(old) > 1 {
				break
			}
			_, _ = c.Post(ctx, r.ID, "The round for Thursday is planned. Five stops, the van leaves at 7:30.")
			_, _ = c.Post(ctx, r.ID, "One parcel for the school weighs 41 kg. Please split it into two, Tag & Twine takes up to 30 kg.")
			_, _ = c.PutSheet(ctx, r.ID, tallystick.Sheet{Name: "Thursday", Text: "Van: the blue one\nLeaves at: 7:30\nOpen: split the parcel for the school\nKeys: at the front desk"})
		}
	}
	// after everything else, a price above the gate: it waits for a person
	if id, err := find(ctx, c, "delivery-day", "Marshal"); err == nil {
		_, err := c.Order(ctx, tallystick.Order{Skill: id, Input: vals{"day": "2027-03-12", "orders": []any{stop("Museum shop", "4", "48.60", "2.4", "5.1"), stop("Town hall", "30", "22.40", "0.8", "-1.9")}}, MaxPrice: 30, Ref: "demo-friday", Wait: 5000, Review: 600})
		first("friday", nil, err)
	}
	// stay connected, as an agent does
	for after := int64(-1); ctx.Err() == nil; {
		ev, err := c.Events(ctx, after, 25*time.Second)
		if err != nil {
			if tallystick.Kind(err) == "key" {
				return err
			}
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
			continue
		}
		for _, e := range ev {
			after = e.ID
			if e.Type == "delivered" && e.Tally > 0 { // for example the invoice that was checked in the end
				if t, err := c.Tally(ctx, e.Tally); err == nil && t.State == "delivered" && t.Verify() == nil && t.Skill == "check-invoice" {
					_, _ = c.Accept(ctx, t.ID)
				}
			}
		}
	}
	return nil
}

// settle waits for the result, looks at it and closes the tally.
func settle(ctx context.Context, c *tallystick.Client, t *tallystick.Tally, check func(vals) error) (*tallystick.Tally, error) {
	for {
		t, err := c.Await(ctx, t.ID)
		if err != nil || t.State != "delivered" {
			return t, err
		}
		if err := t.Verify(); err != nil {
			return t, err
		}
		var bad error
		if check != nil {
			bad = check(t.Output)
		}
		switch {
		case bad == nil:
			return c.Accept(ctx, t.ID)
		case t.Returned == 0:
			if t, err = c.Return(ctx, t.ID, bad.Error()); err != nil {
				return t, err
			}
		default:
			return c.Dispute(ctx, t.ID, bad.Error())
		}
	}
}
