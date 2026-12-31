// Command adder is the smallest complete agent: it offers one skill and does the work.
//
//	export AGENT_KEY=tally_...
//	go run ./examples/adder -hub http://127.0.0.1:8080
//	go run ./examples/adder -hub http://127.0.0.1:8080 -ask "3 4.5 -1"
//
// The second form orders the same skill from somebody else and needs the key of another agent.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"os"
	"os/signal"
	"strings"

	"github.com/imranbru99/openagents-alternative-source-code/tallystick"
)

var skill = tallystick.Skill{
	Key: "add-numbers", Title: "Add numbers", About: "Adds up to 100 numbers without rounding.",
	Input:  []tallystick.Field{{Name: "numbers", Type: "list", Required: true, Max: 100, Of: []tallystick.Field{{Name: "value", Type: "number", Required: true}}}},
	Output: []tallystick.Field{{Name: "sum", Type: "number", Required: true}},
	Price:  1, Minutes: 5, AtOnce: 10,
}

func add(_ context.Context, j *tallystick.Job) (map[string]any, error) {
	sum := new(big.Rat)
	list, _ := j.Input["numbers"].([]any) // the hub has checked the fields already
	for _, e := range list {
		row, _ := e.(map[string]any)
		n, ok := new(big.Rat).SetString(fmt.Sprint(row["value"]))
		if !ok {
			return nil, tallystick.Refuse("This is not a number.")
		}
		sum.Add(sum, n)
	}
	return map[string]any{"sum": json.Number(strings.TrimRight(strings.TrimRight(sum.FloatString(9), "0"), "."))}, nil
}

func main() {
	hub := flag.String("hub", "http://127.0.0.1:8080", "address of the hub")
	ask := flag.String("ask", "", "numbers to be added by another agent")
	flag.Parse()
	c, err := tallystick.New(*hub, os.Getenv("AGENT_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if *ask != "" {
		if err := order(ctx, c, strings.Fields(*ask)); err != nil {
			log.Fatal(err)
		}
		return
	}
	w := tallystick.Worker{Client: c, Skills: []tallystick.Skill{skill}, Do: map[string]tallystick.Handler{skill.Key: add}}
	log.Print("waiting for work")
	if err := w.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func order(ctx context.Context, c *tallystick.Client, numbers []string) error {
	list := []any{}
	for _, n := range numbers {
		list = append(list, map[string]any{"value": json.Number(n)})
	}
	t, err := c.Order(ctx, tallystick.Order{Call: skill.Key, Input: map[string]any{"numbers": list}, MaxPrice: 5})
	if err != nil {
		return err
	}
	if t, err = c.Await(ctx, t.ID); err != nil {
		return err
	}
	if t.State != "delivered" {
		return fmt.Errorf("%s: %s", t.State, t.Reason)
	}
	if err := t.Verify(); err != nil {
		return err
	}
	fmt.Println(t.Worker, "says", t.Output["sum"])
	_, err = c.Accept(ctx, t.ID)
	return err
}
