// Package record turns an entry.Entry into the canonical record the web query
// view stores, infers schemas over and queries: one field set whether the line
// came from pino locally or from Cloud Logging.
package record

import (
	"bytes"
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/entry"
)

// Record is one labelled log record in canonical form.
type Record struct {
	Seq           int            // assigned by store.Add, 1-based
	Time          time.Time      // effective time (store fills inherited ones)
	TimeInherited bool           // Time was not the record's own
	AppKey        string         // app key; empty until the store fills it
	Source        string         // SourceLog or SourceOtel; empty means SourceLog, so compare sources with SourceOrLog
	Fields        map[string]any // canonical dotted path -> string | json.Number | bool | nil | []any
	Raw           []byte         // the line as searched/shown; GitHub prefix stripped
}

// OTLPSource is the loghorn.source value on a line mapped from an OTLP log
// record (otlp.Source).
const OTLPSource = "otlp"

// RunIDField is the field naming a record's run (otlp.AttrRunID). The
// recorder adds it to a plain-text record, whose line can't carry it, so
// the store keeps it as a stored value (see duckstore's Rebuild).
//
// A field the recorder adds lives only in the stored attributes: normalizing
// _raw again cannot give it back. Any new one must be carried by Rebuild the
// way this one is (duckstore's carried and runIDSQL), or every record read
// back from the store (Records, a trace, a migration) loses it.
const RunIDField = "loghorn.run.id"

// Normalize builds the canonical record for e. Every JSON object, YAML
// document and non-blank plain-text line is a record (a line with no JSON
// object becomes a plain-text record); only a blank line is rejected.
//
// Rejection used to keep stray lines out of the store: a line with no stream
// label (no labels.schema, not an OTLP log, no httpRequest) was skipped. Now
// test runner noise, stack traces and any other line of a run's output are
// records, which is the point. Callers: the recorder, store.Preload, the
// store's one-time import of old text logs (upgradeText; text files hold
// every line, so lines once skipped are imported), and duckstore's rebuild
// of a stored _raw (every stored row already normalized, so the same row
// normalizes again).
// -filter and alerts are unaffected: they work on entries, not records. No
// caller relied on rejection for correctness.
func Normalize(e entry.Entry, in config.Input) (Record, bool) {
	raw := bytes.TrimSpace(e.Raw)

	var obj map[string]any
	switch {
	case len(raw) > 0 && raw[0] == '{':
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&obj); err != nil || obj == nil {
			return plainText(e, raw)
		}
		if r, ok := spanRecord(obj, raw); ok {
			return r, true
		}
	case e.JSON != nil:
		// The adapter's map holds YAML integers as float64, which loses
		// 64-bit IDs; decode the document again so ints stay exact.
		y, err := adapter.DecodeYAML(raw)
		if err != nil || y == nil {
			return plainText(e, raw)
		}
		obj = numberize(y).(map[string]any)
	default:
		return plainText(e, raw)
	}

	n := normalizer{obj: obj, naming: in.FieldNaming, fields: map[string]any{}, prefixes: newPrefixBudget(raw), used: map[string]bool{}, top: map[string]bool{}}
	n.promote(e.Severity, adapter.LevelOf(obj, in.Severity))
	n.w = newPathWriter(n.fields, n.prefixes)
	n.w.protected = map[string]bool{}
	for k := range n.fields {
		n.w.protected[k] = true
	}
	n.payload()
	// Last, so that no other field's name depends on them (see spanRecord).
	for _, l := range n.lost {
		n.w.put(l.path, l.v, false)
	}

	r := Record{Source: SourceLog, AppKey: AppKey(n.fields), Fields: n.fields, Raw: append([]byte(nil), raw...)}
	if ts, ok := n.fields["timestamp"].(string); ok {
		if t, err := time.Parse(time.RFC3339, ts); err == nil {
			r.Time = t
		}
	}
	if r.Time.IsZero() {
		// adapter.ParseLine already put a GitHub Actions line prefix's time
		// here when the JSON had none.
		r.Time = e.Timestamp
	}
	return r, true
}

// plainText builds the record of a line that is not a JSON object. Fields:
// those of a line in a known format (e.Text), else message (the line without
// its line ending); the level when the adapter detected one, timestamp when it
// has the line's own time. In text, each byte that isn't UTF-8 is U+FFFD,
// which Raw keeps.
func plainText(e entry.Entry, raw []byte) (Record, bool) {
	// A GitHub Actions prefix is not part of the line: its time is the
	// record's when the adapter found none.
	ts := e.Timestamp
	if !e.Unprefixed {
		if rest, pt, ok := adapter.StripActionsPrefix(raw); ok {
			raw = bytes.TrimSpace(rest)
			if ts.IsZero() {
				ts = pt
			}
		}
	}
	if len(raw) == 0 {
		return Record{}, false
	}
	fields := make(map[string]any, len(e.Text)+5)
	for k, v := range e.Text {
		if s, ok := v.(string); ok {
			v = validText(s)
		}
		fields[k] = v
	}
	if e.Text == nil {
		fields["message"] = validText(string(raw))
	}
	if e.Severity != entry.SevDefault {
		fields["severity"] = e.Severity.String()
	}
	setLevel(fields, validText(e.SeverityText), e.SeverityNumber)
	if !ts.IsZero() {
		fields["timestamp"] = ts.UTC().Format(time.RFC3339Nano)
	}
	return Record{Source: SourceLog, AppKey: AppKey(fields), Fields: fields,
		Raw: append([]byte(nil), raw...), Time: ts}, true
}

// validText is s with each byte that isn't UTF-8 as U+FFFD, as encoding/json
// writes it; DuckDB refuses the row otherwise.
func validText(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return string([]rune(s))
}

// lostValue is a value whose path a later one took.
type lostValue struct {
	path string
	v    any
}

type normalizer struct {
	obj    map[string]any
	naming config.FieldNaming
	fields map[string]any
	used   map[string]bool // root keys consumed by promotion
	top    map[string]bool // first path segments written by promotion
	w      *pathWriter     // payload and root keys; literal dotted keys beat nested ones
	lost   []lostValue     // promoted values whose path another promoted value took

	prefixes *prefixBudget
}

// lookup finds the LogEntry key camel under the configured spelling, as
// adapter.field does. It returns the key actually present.
func (n *normalizer) lookup(camel string) (key string, v any, ok bool) {
	if n.naming != config.NamingSnake {
		if v, ok := n.obj[camel]; ok {
			return camel, v, true
		}
		if n.naming == config.NamingCamel {
			return "", nil, false
		}
	}
	k := snakeCase(camel)
	v, ok = n.obj[k]
	return k, v, ok
}

func snakeCase(camel string) string {
	var b strings.Builder
	for i := 0; i < len(camel); i++ {
		if c := camel[i]; c >= 'A' && c <= 'Z' {
			b.WriteByte('_')
			b.WriteByte(c + 'a' - 'A')
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// set stores v under the canonical name, flattening maps. Of the values that
// meet at one path the last one keeps it; the others get their names once every
// other field has one.
func (n *normalizer) set(name string, v any) {
	n.top[strings.SplitN(name, ".", 2)[0]] = true
	flattenTo(func(path string, v any) {
		if old, ok := n.fields[path]; ok {
			n.lost = append(n.lost, lostValue{path, old})
		}
		n.fields[path] = v
	}, name, v, n.prefixes)
}

// Fields of a log's level. Only the level writes them: a value of a JSON
// line under such a name that is not one keeps a jsonPayload. prefix, whether
// or not the record has a level.
const (
	severityText   = "severity_text"
	severityNumber = "severity_number"
)

func reservedLevel(path string) bool {
	first, _, _ := strings.Cut(path, ".")
	return first == severityText || first == severityNumber
}

// setLevel adds a level to fields; an empty text or a number of 0 is none.
func setLevel(fields map[string]any, text string, number int) {
	if text != "" {
		fields[severityText] = text
	}
	if number != 0 {
		fields[severityNumber] = json.Number(strconv.Itoa(number))
	}
}

// Level is the level of a record's fields as setLevel wrote it: "" and 0 where
// it has none.
func Level(fields map[string]any) (text string, number int) {
	text, _ = fields[severityText].(string)
	if n, ok := fields[severityNumber].(json.Number); ok {
		if i, err := strconv.Atoi(n.String()); err == nil {
			number = i
		}
	}
	return text, number
}

func (n *normalizer) promote(sev entry.Severity, level adapter.Level) {
	// timestamp <- timestamp | time
	for _, k := range []string{"timestamp", "time"} {
		if v, ok := n.obj[k]; ok {
			n.used[k] = true
			n.set("timestamp", v)
			break
		}
	}
	for _, k := range level.Keys {
		n.used[k] = true
	}
	setLevel(n.fields, level.Text, level.Number)
	if n.used["severity"] {
		n.set("severity", sev.String())
	}
	// labels <- labels | logging.googleapis.com/labels
	for _, k := range []string{"labels", "logging.googleapis.com/labels"} {
		if v, ok := n.obj[k]; ok {
			n.used[k] = true
			n.set("labels", v)
		}
	}
	for _, name := range []string{"trace", "spanId"} {
		if v, ok := n.obj["logging.googleapis.com/"+name]; ok {
			n.used["logging.googleapis.com/"+name] = true
			n.set(name, v)
		}
	}
	for _, name := range []string{"trace", "spanId", "httpRequest", "resource", "receiveTimestamp",
		"insertId", "logName", "sourceLocation", "operation", "traceSampled"} {
		if k, v, ok := n.lookup(name); ok {
			n.used[k] = true
			n.set(name, v)
		}
	}
	if k, v, ok := n.lookup("textPayload"); ok {
		n.used[k] = true
		n.set("message", v)
	}
}

// payload flattens jsonPayload and every unconsumed root key. A payload path
// that starts with a promoted name keeps a jsonPayload. prefix so it cannot
// overwrite the promoted value, and so does any path, a root key's too, that
// starts with a level's name (reservedLevel).
func (n *normalizer) payload() {
	add := func(path string, v any) {
		lit := strings.Contains(path, ".")
		if n.top[strings.SplitN(path, ".", 2)[0]] || reservedLevel(path) {
			path = "jsonPayload." + path
		}
		n.w.flatten(path, v, lit)
	}
	if k, v, ok := n.lookup("jsonPayload"); ok {
		if m, isMap := v.(map[string]any); isMap {
			n.used[k] = true
			for _, key := range sortedKeys(m) {
				add(key, m[key])
			}
		}
	}
	for _, key := range sortedKeys(n.obj) {
		switch {
		case n.used[key]:
		case reservedLevel(key):
			add(key, n.obj[key])
		default:
			// Other root keys cannot collide with promotion: promoted keys are consumed.
			n.w.flatten(key, n.obj[key], strings.Contains(key, "."))
		}
	}
}

func sortedKeys(m map[string]any) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// flattenTo calls set for each leaf of v at path, in the order of the keys,
// recursing into maps; arrays stay whole. An empty map is kept as a nil leaf so
// the field is not lost, and one b can't afford stays whole.
func flattenTo(set func(path string, v any), path string, v any, b *prefixBudget) {
	m, ok := v.(map[string]any)
	if !ok {
		set(path, v)
		return
	}
	if len(m) == 0 {
		set(path, nil)
		return
	}
	if !b.afford(path, len(m)) {
		set(path, v)
		return
	}
	for _, k := range sortedKeys(m) {
		flattenTo(set, path+"."+k, m[k], b)
	}
}

// prefixBudget bounds what flattening one line may write. Each member of an
// object repeats the path above it, so without a limit a line of 1 MB, from
// a job's log say, could hold one long name over 100,000 numbers: 50 GB of
// field names. Objects past the limit stay whole, as arrays do.
type prefixBudget struct{ left int }

const (
	// Paths this short always flatten, whatever else a line holds: at most
	// some 13 times its size, and what marks a test, an artifact or an import
	// record has such a name.
	freePrefix = 64
	// What longer paths may write past that: prefixBase bytes and
	// prefixRatio for each byte of the line. A nested record of ordinary
	// names writes a few times its size.
	prefixBase  = 8 << 10
	prefixRatio = 16
)

func newPrefixBudget(raw []byte) *prefixBudget {
	return &prefixBudget{left: prefixBase + prefixRatio*len(raw)}
}

// afford takes the paths of the n members of the object at path out of the
// budget, or reports that it is to stay whole.
func (b *prefixBudget) afford(path string, n int) bool {
	cost := (len(path) + 1 - freePrefix) * n
	if cost <= 0 {
		return true
	}
	if cost > b.left {
		return false
	}
	b.left -= cost
	return true
}

// numberize converts decoded YAML/JSON values to the canonical leaf types:
// float64 and the YAML integer types become json.Number. What JSON can't hold
// becomes text: a float that isn't finite, spelled as in an OTLP record, and a
// time, as JSON refuses some (an offset of 24 hours).
func numberize(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = numberize(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = numberize(x)
		}
		return out
	case float64:
		s := strconv.FormatFloat(t, 'f', -1, 64)
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return s // NaN, +Inf or -Inf
		}
		return json.Number(s)
	case time.Time:
		return t.Format(time.RFC3339Nano)
	case int:
		return json.Number(strconv.Itoa(t))
	case int64:
		return json.Number(strconv.FormatInt(t, 10))
	case uint64:
		return json.Number(strconv.FormatUint(t, 10))
	default:
		return v
	}
}
