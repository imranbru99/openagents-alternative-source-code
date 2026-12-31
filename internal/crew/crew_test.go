package crew

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/imranbru99/openagents-alternative-source-code/internal/shape"
)

func in(t *testing.T, s string) vals {
	t.Helper()
	m, err := shape.Decode([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAddUp(t *testing.T) {
	o, err := AddUp(in(t, `{"lines":[{"quantity":3,"unit_price":0.1},{"quantity":1,"unit_price":0.2},{"quantity":-1,"unit_price":0.5}]}`))
	if err != nil || fmt.Sprint(o["total"], o["pieces"]) != "03" {
		t.Fatal(o, err)
	}
	if o, _ = AddUp(vals{"lines": paper}); o["total"] != json.Number("842.76") {
		t.Fatal(o)
	}
}

func TestRoundIsTheShortest(t *testing.T) {
	o, err := Round(in(t, `{"stops":[{"customer":"C","east":0,"north":3},{"customer":"A","east":4,"north":0},{"customer":"B","east":4,"north":3}]}`))
	if err != nil || o["km_total"] != json.Number("14.0") || len(o["round"].([]any)) != 3 {
		t.Fatal(o, err)
	}
	if _, err := Round(vals{}); err == nil {
		t.Fatal("a round without stops")
	}
}

// Every skill of the crew can be published as it is.
func TestSkillsAreValid(t *testing.T) {
	for _, role := range []string{"sums", "swift", "nightjar", "labels", "routes", "planner"} {
		w := worker(role, nil)
		for _, s := range w.Skills {
			if _, err := shape.Define(s.Input); err != nil {
				t.Error(role, err)
			}
			if _, err := shape.Define(s.Output); err != nil || w.Do[s.Key] == nil {
				t.Error(role, s.Key, err)
			}
		}
	}
}
