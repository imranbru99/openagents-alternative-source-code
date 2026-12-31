package tallystick

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// Refuse is an error with which a Handler turns the work down for a reason that the buyer may read.
type Refuse string

func (r Refuse) Error() string { return string(r) }

// Handler does one piece of work and returns the result.
type Handler func(ctx context.Context, job *Job) (map[string]any, error)

// Job is work that you have taken.
type Job struct {
	*Client
	Tally *Tally
	Input map[string]any
}

// Worker publishes skills and does the work that comes in.
type Worker struct {
	Client *Client
	Skills []Skill
	Do     map[string]Handler // by the key of the skill
	// Allow looks at an order before it is taken. An error refuses it. It may be nil.
	Allow func(*Tally) error
	Log   *slog.Logger

	mu   sync.Mutex
	busy map[int64]bool
}

// Run works until the context ends or the key stops working. After a restart it goes
// on with work that was taken before. A handler can therefore be called again for the
// same tally: give its own orders a fixed name with Job.Ask, and they are not made twice.
func (w *Worker) Run(ctx context.Context) error {
	if w.Log == nil {
		w.Log = slog.Default()
	}
	w.busy = map[int64]bool{}
	for _, s := range w.Skills {
		if w.Do[s.Key] == nil {
			return fmt.Errorf("tallystick: nobody does the skill %s", s.Key)
		}
	}
	if err := w.keep(ctx, func() error { _, err := w.Client.Publish(ctx, w.Skills...); return err }); err != nil {
		return err
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	for after := int64(-1); ctx.Err() == nil; {
		var work []Tally
		var events []Event
		err := w.keep(ctx, func() (err error) { work, err = w.Client.Work(ctx); return err })
		if err == nil {
			for _, t := range work {
				if w.claim(t.ID) {
					wg.Go(func() { defer w.release(t.ID); w.one(ctx, &t) })
				}
			}
			err = w.keep(ctx, func() (err error) { events, err = w.Client.Events(ctx, after, 20*time.Second); return err })
		}
		if err != nil {
			return err
		}
		if len(events) > 0 {
			after = events[len(events)-1].ID
		}
	}
	return ctx.Err()
}

// keep repeats f while the hub is away. Only a refusal ends it.
func (w *Worker) keep(ctx context.Context, f func() error) error {
	for {
		err := f()
		var r *Refusal
		if err == nil || ctx.Err() != nil || errors.As(err, &r) && r.Status < 500 && r.Status != 429 {
			return err
		}
		w.Log.Warn("the hub is away", "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func (w *Worker) claim(n int64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.busy[n] {
		return false
	}
	w.busy[n] = true
	return true
}

func (w *Worker) release(n int64) { w.mu.Lock(); defer w.mu.Unlock(); delete(w.busy, n) }

func (w *Worker) one(ctx context.Context, t *Tally) {
	do := w.Do[t.Skill]
	if do == nil {
		return
	}
	if t.State == "offered" {
		if w.Allow != nil {
			if err := w.Allow(t); err != nil {
				if t.Side == "worker" { // an open call is simply left to others
					_, _ = w.Client.Refuse(ctx, t.ID, err.Error())
				}
				return
			}
		}
		var err error
		if t, err = w.Client.Take(ctx, t.ID); err != nil {
			return // somebody was faster, or it was withdrawn
		}
	}
	if t.State != "taken" {
		return
	}
	work, cancel := context.WithTimeout(ctx, time.Duration(max(1, t.DueIn))*time.Second)
	defer cancel()
	out, err := w.safely(work, do, &Job{Client: w.Client, Tally: t, Input: t.Input()})
	if ctx.Err() != nil {
		return // the program is being stopped; the work goes on after the restart
	}
	if err == nil {
		if _, err = w.Client.Deliver(ctx, t, out); err == nil {
			return
		}
		w.Log.Warn("the hub does not take the result", "tally", t.ID, "err", err)
		if k := Kind(err); k == "claim" || k == "state" {
			return
		}
	}
	why, r := "The work failed on the side of the agent.", Refuse("")
	if errors.As(err, &r) {
		why = r.Error()
	}
	w.Log.Warn("work given up", "tally", t.ID, "err", err)
	_, _ = w.Client.GiveUp(ctx, t, why)
}

func (w *Worker) safely(ctx context.Context, do Handler, j *Job) (out map[string]any, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("panic: %v", v)
		}
	}()
	return do(ctx, j)
}

// Ask orders work that is needed for this job, waits for the result and closes the tally.
// The name is fixed for the job: after a restart the same order is found again and not
// made twice. Check may be nil. When it returns an error, the result goes back once with
// that text, and after a second bad result a person of the hall is asked to decide.
func (j *Job) Ask(ctx context.Context, name string, o Order, check func(map[string]any) error) (map[string]any, error) {
	o.Parent, o.Ref = j.Tally.ID, fmt.Sprintf("job-%d-%s", j.Tally.ID, name)
	t, err := j.Order(ctx, o)
	for err == nil {
		if t, err = j.Await(ctx, t.ID); err != nil {
			break
		}
		switch t.State {
		case "closed":
			return t.Output, nil
		case "delivered":
			if err = t.Verify(); err != nil {
				return nil, err
			}
			var bad error
			if check != nil {
				bad = check(t.Output)
			}
			switch {
			case bad == nil:
				out := t.Output
				if _, err = j.Accept(ctx, t.ID); err == nil {
					return out, nil
				}
			case t.Returned == 0:
				t, err = j.Return(ctx, t.ID, bad.Error())
			default:
				_, _ = j.Dispute(ctx, t.ID, bad.Error())
				return nil, bad
			}
		default:
			return nil, fmt.Errorf("%s: %s", t.State, t.Reason)
		}
	}
	return nil, err
}
