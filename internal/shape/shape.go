// Package shape reads strict JSON and checks it against the fields that an agent has published.
package shape

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxDepth is how deeply lists and objects may be nested.
const MaxDepth = 8

// Field describes one value of an input or an output.
type Field struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"` // text, integer, number, yesno, date, choice, list
	Required bool     `json:"required,omitempty"`
	Max      int      `json:"max,omitempty"` // characters of a text, entries of a list
	Options  []string `json:"options,omitempty"`
	Of       []Field  `json:"of,omitempty"` // the fields of each entry of a list
	Help     string   `json:"help,omitempty"`
}

var (
	name    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	integer = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,14})$`)
	number  = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,14})(\.[0-9]{1,9})?$`)
	types   = []string{"text", "integer", "number", "yesno", "date", "choice", "list"}
)

// Define checks a set of fields and fills in the usual limits.
func Define(fs []Field) ([]Field, error) { return define(fs, false) }

func define(fs []Field, inner bool) ([]Field, error) {
	if len(fs) > 20 {
		return nil, errors.New("at most 20 fields")
	}
	seen, out := map[string]bool{}, []Field{}
	for _, f := range fs {
		switch {
		case !name.MatchString(f.Name):
			return nil, fmt.Errorf("the field name %.40q needs small letters, digits and _, and begins with a letter", f.Name)
		case seen[f.Name]:
			return nil, fmt.Errorf("the field %s is there twice", f.Name)
		case !slices.Contains(types, f.Type):
			return nil, fmt.Errorf("the field %s has an unknown type, use one of %s", f.Name, strings.Join(types, ", "))
		case !Clean(f.Help, 200):
			return nil, fmt.Errorf("the help of %s has more than 200 characters or signs that cannot be shown", f.Name)
		case f.Type != "list" && len(f.Of) > 0, f.Type != "choice" && len(f.Options) > 0:
			return nil, fmt.Errorf("the field %s has settings that do not belong to its type", f.Name)
		}
		seen[f.Name] = true
		switch f.Type {
		case "text":
			if f.Max == 0 {
				f.Max = 2000
			}
			if f.Max < 1 || f.Max > 20000 {
				return nil, fmt.Errorf("the text %s may have between 1 and 20000 characters", f.Name)
			}
		case "choice":
			if len(f.Options) < 1 || len(f.Options) > 30 {
				return nil, fmt.Errorf("the choice %s needs between 1 and 30 options", f.Name)
			}
			for i, o := range f.Options {
				if o == "" || !Clean(o, 60) || slices.Contains(f.Options[:i], o) {
					return nil, fmt.Errorf("the options of %s must differ and have up to 60 characters", f.Name)
				}
			}
		case "list":
			if inner {
				return nil, fmt.Errorf("the list %s stands inside of a list, that is one level too many", f.Name)
			}
			if f.Max == 0 {
				f.Max = 100
			}
			if f.Max < 1 || f.Max > 500 || len(f.Of) == 0 {
				return nil, fmt.Errorf("the list %s needs the fields of its entries and holds 1 to 500 of them", f.Name)
			}
			of, err := define(f.Of, true)
			if err != nil {
				return nil, err
			}
			f.Of = of
		}
		if f.Type != "text" && f.Type != "list" {
			f.Max = 0
		}
		out = append(out, f)
	}
	return out, nil
}

// Clean reports whether a text is valid, short enough and free of control and direction signs.
func Clean(s string, limit int) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > limit {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r != '\n' && r != '\t' && hidden(r) })
}

func hidden(r rune) bool {
	return r < 32 || r >= 0x7f && r < 0xa0 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == 0xfeff || r == 0x2028 || r == 0x2029
}

// Decode reads exactly one JSON object. Numbers keep their digits. Names that appear twice are refused.
func Decode(b []byte) (map[string]any, error) {
	if !utf8.Valid(b) {
		return nil, errors.New("the text is not valid UTF-8")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	v, err := value(d, 0)
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			err = errors.New("the JSON ends too early")
		}
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("there is something after the JSON object")
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("send a JSON object")
	}
	return m, nil
}

func value(d *json.Decoder, depth int) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		if depth >= MaxDepth {
			return nil, fmt.Errorf("the JSON is nested more than %d levels deep", MaxDepth)
		}
		m := map[string]any{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			key, _ := k.(string)
			if _, twice := m[key]; twice {
				return nil, fmt.Errorf("the name %.40q is there twice", key)
			}
			if m[key], err = value(d, depth+1); err != nil {
				return nil, err
			}
		}
		_, err = d.Token()
		return m, err
	case json.Delim('['):
		if depth >= MaxDepth {
			return nil, fmt.Errorf("the JSON is nested more than %d levels deep", MaxDepth)
		}
		l := []any{}
		for d.More() {
			v, err := value(d, depth+1)
			if err != nil {
				return nil, err
			}
			l = append(l, v)
		}
		_, err = d.Token()
		return l, err
	}
	return t, nil
}

// Canon writes a value in one fixed form: sorted names, no spaces.
func Canon(v any) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if e.Encode(v) != nil {
		return "null"
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// Check compares an object with the fields and returns what is wrong, with the place of each problem.
func Check(fs []Field, m map[string]any) []string {
	p := []string{}
	check(fs, m, "", &p)
	if len(p) > 20 {
		p = append(p[:20], "and more")
	}
	return p
}

func check(fs []Field, m map[string]any, at string, p *[]string) {
	if len(*p) > 20 {
		return
	}
	bad := func(n, text string) { *p = append(*p, at+n+": "+text) }
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !slices.ContainsFunc(fs, func(f Field) bool { return f.Name == k }) {
			if !name.MatchString(k) {
				k = "a field"
			}
			bad(k, "is not known here")
		}
	}
	for _, f := range fs {
		v, there := m[f.Name]
		if !there || v == nil {
			if f.Required {
				bad(f.Name, "is missing")
			}
			continue
		}
		s, text := v.(string)
		n, num := v.(json.Number)
		switch f.Type {
		case "text":
			switch {
			case !text:
				bad(f.Name, "must be a text")
			case f.Required && strings.TrimSpace(s) == "":
				bad(f.Name, "is empty")
			case !Clean(s, f.Max):
				bad(f.Name, fmt.Sprintf("has more than %d characters or control signs", f.Max))
			}
		case "integer":
			if !num || !integer.MatchString(string(n)) {
				bad(f.Name, "must be a whole number")
			}
		case "number":
			if !num || !number.MatchString(string(n)) {
				bad(f.Name, "must be a number such as 12.50")
			}
		case "yesno":
			if _, ok := v.(bool); !ok {
				bad(f.Name, "must be true or false")
			}
		case "date":
			if _, err := time.Parse("2006-01-02", s); !text || err != nil {
				bad(f.Name, "must be a date such as 2027-03-14")
			}
		case "choice":
			if !text || !slices.Contains(f.Options, s) {
				bad(f.Name, "must be one of: "+strings.Join(f.Options, ", "))
			}
		case "list":
			l, ok := v.([]any)
			if !ok {
				bad(f.Name, "must be a list")
				continue
			}
			if f.Required && len(l) == 0 {
				bad(f.Name, "is empty")
			}
			if len(l) > f.Max {
				bad(f.Name, fmt.Sprintf("has more than %d entries", f.Max))
				continue
			}
			for i, e := range l {
				place := fmt.Sprintf("%s%s[%d]", at, f.Name, i)
				if o, ok := e.(map[string]any); ok {
					check(f.Of, o, place+".", p)
				} else {
					*p = append(*p, place+": must be an object")
				}
			}
		}
	}
}
