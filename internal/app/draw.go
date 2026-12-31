package app

import (
	"encoding/json"
	"fmt"
	"html/template"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/imranbru99/openagents-alternative-source-code/internal/platform"
	"github.com/imranbru99/openagents-alternative-source-code/internal/shape"
)

// stick draws a tally as a split stick: the upper half belongs to the side that ordered,
// the lower half to the one that works. Each notch goes through both.
func stick(notches []Row, y Row, big bool) template.HTML {
	w, h, pad, step := 190, 20, 10, 17
	if big {
		w, h, pad, step = 1000, 150, 64, 0
	}
	most := 10
	if len(notches) > most {
		notches = notches[len(notches)-most:]
	}
	if big {
		step = (w - 2*pad) / max(1, max(len(notches)-1, 5))
	}
	state := y.S("state")
	top, mid, bot, gap := 2, h/2, h-2, 2
	if big {
		top, mid, bot, gap = 44, 75, 106, 5
	}
	if state == "closed" || state == "decided" {
		gap = 0
	}
	var b strings.Builder
	what := "Record with " + strconv.Itoa(len(notches)) + " notches, " + label(state)
	fmt.Fprintf(&b, `<svg class="stick st-%s%s" viewBox="0 0 %d %d" role="img" aria-label="%s">`, state, map[bool]string{true: " big"}[big], w, h, template.HTMLEscapeString(what))
	end := w - 2
	if big {
		end = w - 8
	}
	fmt.Fprintf(&b, `<path class="stock" d="M4 %d H%d V%d H2 V%d z"/><path class="foil" d="M2 %d H%d V%d H4 L2 %d z"/>`, top, end, mid-gap, top+3, mid+gap, end-map[bool]int{true: 26, false: 5}[big], bot, bot-3)
	r := 4
	if big {
		r = 9
	}
	last := [2]int{-999, -999}
	for i, n := range notches {
		x := pad + i*step
		upper := n.S("who") == fmt.Sprintf("agent:%d", y.I("buyer_id")) || n.S("who") == "person" && n.S("what") != "decided"
		lower := n.S("who") == fmt.Sprintf("agent:%d", y.I("worker_id")) && !upper
		class := "hub"
		if upper {
			class = "up"
		} else if lower {
			class = "low"
		}
		fmt.Fprintf(&b, `<path class="cut %s" d="M%d %d L%d %d L%d %d z"/><path class="cut %s" d="M%d %d L%d %d L%d %d z"/>`, class, x-r, mid-gap, x+r, mid-gap, x, mid-gap-r*2+2, class, x-r, mid+gap, x+r, mid+gap, x, mid+gap+r*2-2)
		if big {
			row, ty, sy := 0, 18, 34
			if !upper {
				row, ty, sy = 1, 126, 142
			}
			if x-last[row] < 104 { // no room for the words, the list below has them
				continue
			}
			last[row] = x
			fmt.Fprintf(&b, `<text class="t %s" x="%d" y="%d">%s</text><text class="s" x="%d" y="%d">%s</text>`, class, x, ty, template.HTMLEscapeString(n.S("what")), x, sy, template.HTMLEscapeString(platform.Trunc(16, n.S("name"))))
		}
	}
	if state == "broken" || state == "refused" || state == "lapsed" || state == "withdrawn" {
		x := pad + len(notches)*step - step/2
		if big {
			x = min(x, w-90)
		} else {
			x = min(x, w-16)
		}
		fmt.Fprintf(&b, `<path class="crack" d="M%d %d l%d %d l%d %d l%d %d"/>`, x, top-1, r, (bot-top)/3+1, -r*2, (bot-top)/3, r, (bot-top)/3+1)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// Value is one field of an input or a result, ready to be shown.
type Value struct {
	Name, Text string
	Heads      []string
	Cells      [][]string
}

func plain(v any) string {
	switch x := v.(type) {
	case nil:
		return "–"
	case string:
		return x
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case json.Number:
		return x.String()
	}
	return shape.Canon(v)
}

func values(fs []shape.Field, m map[string]any) []Value {
	out := []Value{}
	for _, f := range fs {
		v, there := m[f.Name]
		if !there {
			continue
		}
		o := Value{Name: strings.ReplaceAll(f.Name, "_", " ")}
		if l, ok := v.([]any); ok {
			for _, h := range f.Of {
				o.Heads = append(o.Heads, strings.ReplaceAll(h.Name, "_", " "))
			}
			for _, e := range l {
				row, em := []string{}, map[string]any{}
				if x, ok := e.(map[string]any); ok {
					em = x
				}
				for _, h := range f.Of {
					row = append(row, plain(em[h.Name]))
				}
				o.Cells = append(o.Cells, row)
			}
		} else {
			o.Text = plain(v)
		}
		out = append(out, o)
	}
	return out
}

// raw shows an input for which no fields are known yet.
func raw(m map[string]any) []Value {
	fs := []shape.Field{}
	for _, k := range sortedKeys(m) {
		f := shape.Field{Name: k}
		if l, ok := m[k].([]any); ok {
			seen := map[string]bool{}
			for _, e := range l {
				if o, ok := e.(map[string]any); ok {
					for _, n := range sortedKeys(o) {
						if !seen[n] {
							seen[n] = true
							f.Of = append(f.Of, shape.Field{Name: n})
						}
					}
				}
			}
		}
		fs = append(fs, f)
	}
	return values(fs, m)
}

// Input is a field of an order form.
type Input struct {
	shape.Field
	Label, Value, Columns string
	Long                  bool
}

func inputs(fs []shape.Field, m map[string]any) []Input {
	out := []Input{}
	for _, f := range fs {
		i := Input{Field: f, Label: strings.ReplaceAll(f.Name, "_", " "), Long: f.Type == "text" && f.Max > 200}
		if v, ok := m[f.Name]; ok && v != nil {
			i.Value = plain(v)
			if b, is := v.(bool); is {
				i.Value = map[bool]string{true: "1"}[b]
			}
		}
		if f.Type == "list" {
			i.Value = ""
			cols := []string{}
			for _, c := range f.Of {
				cols = append(cols, strings.ReplaceAll(c.Name, "_", " "))
			}
			i.Columns = strings.Join(cols, "; ")
			l, _ := m[f.Name].([]any)
			for _, e := range l {
				o, _ := e.(map[string]any)
				cells := []string{}
				for _, c := range f.Of {
					t := ""
					if v, ok := o[c.Name]; ok && v != nil {
						t = plain(v)
					}
					cells = append(cells, strings.NewReplacer("\t", " ", "\n", " ").Replace(t))
				}
				sep := "; "
				if strings.Contains(strings.Join(cells, ""), ";") {
					sep = "\t"
				}
				i.Value += strings.Join(cells, sep) + "\n"
			}
		}
		out = append(out, i)
	}
	return out
}

// one reads a single value of a form. Whether it fits is checked by shape.Check afterwards.
func oneValue(f shape.Field, s string) (any, bool) {
	s = strings.TrimSpace(s)
	switch f.Type {
	case "yesno":
		return s == "1" || s == "yes" || s == "true", true
	case "integer", "number":
		if s == "" {
			return nil, false
		}
		var n json.Number
		if json.Unmarshal([]byte(s), &n) != nil {
			return s, true
		}
		return n, true
	}
	return s, s != ""
}

func fromForm(fs []shape.Field, get func(string) string) map[string]any {
	m := map[string]any{}
	for _, f := range fs {
		s := strings.ReplaceAll(get("in_"+f.Name), "\r", "")
		if f.Type != "list" {
			if v, ok := oneValue(f, s); ok {
				m[f.Name] = v
			}
			continue
		}
		l := []any{}
		for _, line := range strings.Split(s, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			sep := ";"
			if strings.Contains(line, "\t") {
				sep = "\t"
			}
			o := map[string]any{}
			parts := strings.Split(line, sep)
			for i, c := range f.Of {
				if i < len(parts) {
					if i == len(f.Of)-1 {
						parts[i] = strings.Join(parts[i:], sep)
					}
					if v, ok := oneValue(c, parts[i]); ok {
						o[c.Name] = v
					}
				}
			}
			l = append(l, o)
		}
		if len(l) > 0 {
			m[f.Name] = l
		}
	}
	return m
}

// cell keeps spreadsheet programs from running a text as a formula.
func cell(s string) string {
	t := strings.TrimLeft(s, " \t\r\n\u00a0\ufeff\u3000")
	r, _ := utf8.DecodeRuneInString(t)
	if t != "" && strings.ContainsRune("=+-@＝＋－＠", r) || s != "" && strings.ContainsRune("\t\r", rune(s[0])) {
		if _, err := strconv.ParseFloat(s, 64); err != nil {
			return "'" + s
		}
	}
	return s
}
