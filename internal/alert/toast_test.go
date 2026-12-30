package alert

import (
	"regexp"
	"strings"
	"testing"
)

// Text that would run code in, or end, the PowerShell here-string or the
// CDATA section go-toast puts it in unescaped.
var toastUnsafe = regexp.MustCompile("[$`]|]]>|[\"\u201c\u201d\u201e]@")

func TestToastText(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"boom", "boom"},
		{"x ]]>< $(calc)", "x ]] >< ＄(calc)"},
		{"${env:PATH} costs $5", "＄{env:PATH} costs ＄5"},
		{"no `n column", "no 'n column"},
		{"a\n\"@\ncalc", "a\n\" @\ncalc"},
		// PowerShell takes typographic double quotes as ".
		{"a\n\u201c@\n\u201d@\n\u201e@", "a\n\u201c @\n\u201d @\n\u201e @"},
		{"]]]>]]>", "]]] >]] >"},
		{`say "hi" to a@b [x] > 1`, `say "hi" to a@b [x] > 1`},
	} {
		got := toastText(c.in)
		if got != c.want {
			t.Errorf("toastText(%q) = %q, want %q", c.in, got, c.want)
		}
		if m := toastUnsafe.FindString(got); m != "" {
			t.Errorf("toastText(%q) = %q still holds %q", c.in, got, m)
		}
	}
}

// Only Windows gets the rewritten text, with and without sound.
func TestNotifierToastTextOnWindowsOnly(t *testing.T) {
	const in = "[ERROR] x ]]>< $(calc)"
	for _, c := range []struct {
		goos string
		safe bool
	}{{"windows", true}, {"darwin", false}, {"linux", false}} {
		for _, sound := range []bool{true, false} {
			rec := stubBeeep(t)
			orig := goos
			t.Cleanup(func() { goos = orig })
			goos = c.goos
			if err := (BeeepNotifier{Sound: sound}).Notify(in, in); err != nil {
				t.Fatal(err)
			}
			want := in
			if c.safe {
				want = strings.NewReplacer("]]>", "]] >", "$", "＄").Replace(in)
			}
			if rec.title != want || rec.body != want {
				t.Errorf("%s sound=%v: got %q / %q, want %q", c.goos, sound, rec.title, rec.body, want)
			}
		}
	}
}
