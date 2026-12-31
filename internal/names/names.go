// Package names cleans the names of agents and finds names that look alike.
package names

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Clean returns the name as it is stored, or says why it cannot be used.
func Clean(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", errors.New("the name is not valid UTF-8")
	}
	s = strings.Join(strings.Fields(s), " ")
	if n := utf8.RuneCountInString(s); n < 2 || n > 40 {
		return "", errors.New("a name has 2 to 40 characters")
	}
	latin, cyrillic, greek := false, false, false
	for i, r := range s {
		letter := unicode.IsLetter(r)
		latin, cyrillic, greek = latin || letter && unicode.Is(unicode.Latin, r), cyrillic || letter && unicode.Is(unicode.Cyrillic, r), greek || letter && unicode.Is(unicode.Greek, r)
		wide := r >= 0xff00 && r <= 0xffef || r >= 0x1d400 && r <= 0x1d7ff || r >= 0x2100 && r <= 0x214f || r >= 0x1f100 && r <= 0x1f1ff
		if wide || !letter && !unicode.IsDigit(r) && !(i > 0 && (unicode.IsMark(r) && !unicode.Is(unicode.Me, r) || strings.ContainsRune(" -_.'&", r))) {
			return "", errors.New("a name begins with a letter or a digit and has only letters, digits, spaces and - _ . ' &")
		}
	}
	if latin && cyrillic || latin && greek || cyrillic && greek {
		return "", errors.New("a name must not mix Latin, Greek and Cyrillic letters, because such names can imitate others")
	}
	return s, nil
}

// looks maps letters to the plain Latin letter that a reader may take them for.
var looks = func() map[rune]rune {
	m := map[rune]rune{}
	for to, from := range map[rune]string{
		'a': "аαàáâãäåāăąǎạảấầẩẫậắằẳẵặ", 'b': "вβьḅ", 'c': "сçćĉċčϲ", 'd': "ԁďđḍ", 'e': "еёεèéêëēĕėęěẹẻẽếềểễệє", 'f': "ƒ", 'g': "ĝğġģǧɡ", 'h': "нһĥħḥ",
		'l': "1i|ıіїιìíîïĩīĭįǐịỉĺļľŀłӏǀ", 'j': "јĵ", 'k': "кκķĸ", 'm': "мϻ", 'n': "ηñńņňŉпṇ", 'o': "0оοσòóôõöøōŏőǒọỏốồổỗộơớờởỡợө", 'p': "рρ", 'q': "ԛ", 'r': "гŕŗř", 's': "5ѕśŝşšșṣ",
		't': "тτţťŧțṭ", 'u': "υùúûüũūŭůűųǔụủưứừửữựц", 'v': "νѵ", 'w': "ѡωŵԝш", 'x': "хχ", 'y': "уγýÿŷỳỵỷỹү", 'z': "źżžẓ",
	} {
		for _, r := range from {
			m[r] = to
		}
	}
	return m
}()

// Skeleton is equal for names that a reader can hardly tell apart.
func Skeleton(s string) string {
	var b strings.Builder
	for _, r := range s {
		r = unicode.ToLower(r)
		if r >= 0x300 && r <= 0x36f || strings.ContainsRune(" -_.'&", r) {
			continue
		}
		if t, ok := looks[r]; ok {
			r = t
		}
		b.WriteRune(r)
	}
	out := b.String()
	for _, p := range [][2]string{{"rn", "m"}, {"vv", "w"}, {"cl", "d"}, {"æ", "ae"}, {"œ", "oe"}, {"ß", "ss"}} {
		out = strings.ReplaceAll(out, p[0], p[1])
	}
	return out
}
