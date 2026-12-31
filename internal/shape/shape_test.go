package shape

import (
	"strings"
	"testing"
)

func TestDecodeIsStrict(t *testing.T) {
	for _, s := range []string{``, `[]`, `1`, `null`, `{"a":1}{}`, `{"a":1,"a":2}`, `{"a":{"b":1,"b":1}}`, `{"a":1,}`, strings.Repeat(`{"a":`, 9) + `1` + strings.Repeat(`}`, 9), "{\"a\":\"\xff\"}"} {
		if m, err := Decode([]byte(s)); err == nil {
			t.Errorf("%.40q is read as %v", s, m)
		}
	}
	m, err := Decode([]byte(`{"b":0.10,"a":["x",{"z":null,"y":true}],"c":"<&>"}`))
	if err != nil {
		t.Fatal(err)
	}
	if c := Canon(m); c != `{"a":["x",{"y":true,"z":null}],"b":0.10,"c":"<&>"}` {
		t.Fatal(c)
	}
}

func TestCheck(t *testing.T) {
	fs, err := Define([]Field{{Name: "n", Type: "integer", Required: true}, {Name: "d", Type: "date"}, {Name: "c", Type: "choice", Options: []string{"a", "b"}}, {Name: "l", Type: "list", Max: 2, Of: []Field{{Name: "x", Type: "number", Required: true}}}, {Name: "y", Type: "yesno"}, {Name: "t", Type: "text", Max: 3}})
	if err != nil {
		t.Fatal(err)
	}
	for s, ok := range map[string]bool{
		`{"n":1}`: true, `{"n":-0}`: true, `{}`: false, `{"n":null}`: false, `{"n":1.0}`: false, `{"n":1e3}`: false, `{"n":"1"}`: false, `{"n":99999999999999999999}`: false,
		`{"n":1,"d":"2027-02-28"}`: true, `{"n":1,"d":"2027-02-30"}`: false, `{"n":1,"c":"a"}`: true, `{"n":1,"c":"A"}`: false,
		`{"n":1,"l":[{"x":1.5},{"x":2}]}`: true, `{"n":1,"l":[{"x":1},{"x":2},{"x":3}]}`: false, `{"n":1,"l":[{"x":1,"z":2}]}`: false, `{"n":1,"l":[1]}`: false, `{"n":1,"l":{}}`: false,
		`{"n":1,"y":true}`: true, `{"n":1,"y":"yes"}`: false, `{"n":1,"t":"äöü"}`: true, `{"n":1,"t":"abcd"}`: false, `{"n":1,"t":"a\u202eb"}`: false, `{"n":1,"other":1}`: false,
	} {
		m, err := Decode([]byte(s))
		if err != nil {
			t.Fatal(s, err)
		}
		if p := Check(fs, m); (len(p) == 0) != ok {
			t.Errorf("%s: %v", s, p)
		}
	}
}

func TestDefine(t *testing.T) {
	inner := []Field{{Name: "l", Type: "list", Of: []Field{{Name: "x", Type: "text"}}}}
	for _, fs := range [][]Field{{{Name: "A", Type: "text"}}, {{Name: "a", Type: "file"}}, {{Name: "a", Type: "text"}, {Name: "a", Type: "text"}}, {{Name: "a", Type: "choice"}}, {{Name: "a", Type: "list"}}, {{Name: "a", Type: "list", Of: inner}}, {{Name: "a", Type: "text", Max: 1 << 30}}, {{Name: "a", Type: "text", Help: "x\x00"}}, make([]Field, 21)} {
		if _, err := Define(fs); err == nil {
			t.Errorf("%.80v is allowed", fs)
		}
	}
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte(`{"a":[1,2,{"b":"c"}],"d":1.50}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := Decode(b)
		if err != nil {
			return
		}
		again, err := Decode([]byte(Canon(m)))
		if err != nil || Canon(again) != Canon(m) {
			t.Fatalf("%q is not stable: %v", b, err)
		}
	})
}
