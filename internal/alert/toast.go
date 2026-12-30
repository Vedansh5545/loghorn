package alert

import "strings"

// toastReplacer rewrites what is unsafe in the text of a Windows toast.
// PowerShell reads the typographic double quotes as ".
var toastReplacer = strings.NewReplacer(
	"]]>", "]] >",
	"$", "＄", // fullwidth: looks the same, means nothing to PowerShell
	"`", "'",
	"\"@", "\" @", "\u201c@", "\u201c @", "\u201d@", "\u201d @", "\u201e@", "\u201e @",
)

// toastText makes log text safe for a Windows toast. go-toast (under beeep)
// writes it unescaped into a CDATA section and, when the COM call fails, puts
// that XML in an expandable PowerShell here-string (@"…"@): there $(…) runs
// as code and "@ at the start of a line ends the string, so a logged request
// could run commands. The text is shown as it is when COM works, so it is
// reworded rather than escaped.
func toastText(s string) string { return toastReplacer.Replace(s) }
