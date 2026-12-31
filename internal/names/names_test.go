package names

import "testing"

func TestSkeleton(t *testing.T) {
	for _, p := range [][2]string{{"Paypal", "Pаypаl"}, {"Paypal", "Paypa1"}, {"modern", "modem"}, {"İris", "iris"}, {"Straße", "STRASSE"}, {"Café", "Cafe\u0301"}, {"Tag & Twine", "tagtwine"}} {
		if Skeleton(p[0]) != Skeleton(p[1]) {
			t.Errorf("%q and %q look alike: %q %q", p[0], p[1], Skeleton(p[0]), Skeleton(p[1]))
		}
	}
	if Skeleton("Abacus") == Skeleton("Marshal") || Skeleton("שלום") == Skeleton("עולם") {
		t.Error("different names are the same")
	}
}

func TestClean(t *testing.T) {
	for _, s := range []string{"a", "\u202eabc", "a\u200bb", "aа", "a\x00b", "ａｂｃ", "-abc", "<b>x", "a/b", "\xffab"} {
		if n, err := Clean(s); err == nil {
			t.Errorf("%q is allowed as %q", s, n)
		}
	}
	if n, err := Clean("  Tag \n & Twine "); err != nil || n != "Tag & Twine" {
		t.Error(n, err)
	}
}
