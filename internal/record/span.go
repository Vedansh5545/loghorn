package record

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Sources of a record: the log file's records, or spans from -otel.
const (
	SourceLog  = "log"
	SourceOtel = "otel"
)

// SourceOrLog returns the record's source; an empty Source means SourceLog.
func (r Record) SourceOrLog() string {
	if r.Source == "" {
		return SourceLog
	}
	return r.Source
}

// ParseSource validates a source value; "" means SourceLog.
func ParseSource(s string) (string, bool) {
	switch s {
	case "", SourceLog:
		return SourceLog, true
	case SourceOtel:
		return SourceOtel, true
	}
	return "", false
}

// DefaultApp is the app key of a record that names none, until the store
// is given another fallback.
const DefaultApp = "default"

// AppKey returns the app a record belongs to: the first non-empty
// string among the service namespace, service name and GCP service_name
// fields, else "".
func AppKey(fields map[string]any) string {
	for _, k := range []string{"otel.resource.service.namespace", "service.namespace", "service.name", "resource.labels.service_name"} {
		if v, _ := fields[k].(string); v != "" {
			return v
		}
	}
	return ""
}

// isSpan reports whether obj has span shape: string span_id and start, and no
// labels.schema in any spelling (such a line is a log line).
func isSpan(obj map[string]any) bool {
	if _, ok := obj["span_id"].(string); !ok {
		return false
	}
	if _, ok := obj["start"].(string); !ok {
		return false
	}
	if _, ok := obj["labels.schema"]; ok {
		return false
	}
	for _, k := range []string{"labels", "logging.googleapis.com/labels"} {
		if m, ok := obj[k].(map[string]any); ok {
			if _, ok := m["schema"]; ok {
				return false
			}
		}
	}
	return true
}

// NormalizeSpan builds the record for a span line. It returns false unless the
// line is a JSON object of span shape.
func NormalizeSpan(line []byte) (Record, bool) {
	raw := bytes.TrimSpace(line)
	if len(raw) == 0 || raw[0] != '{' {
		return Record{}, false
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return Record{}, false
	}
	return spanRecord(obj, raw)
}

// spanRecord converts an already decoded span-shaped object.
func spanRecord(obj map[string]any, raw []byte) (Record, bool) {
	if !isSpan(obj) {
		return Record{}, false
	}
	fields := map[string]any{}
	prefixes := newPrefixBudget(raw)
	// Of the line's own values that meet at one path the last one written keeps
	// it: a dotted key sorts after the nested spelling of its path, so it wins,
	// and the fields computed below win over the line's. The others get their
	// names at the end.
	var lost []lostValue
	set := func(path string, v any) {
		if old, ok := fields[path]; ok {
			lost = append(lost, lostValue{path, old})
		}
		fields[path] = v
	}
	for _, k := range sortedKeys(obj) {
		switch {
		case k == "attributes":
		case reservedLevel(k):
			// A span has no level, and the store fills those columns for logs
			// only.
			flattenTo(set, "attributes."+k, obj[k], prefixes)
		default:
			flattenTo(set, k, obj[k], prefixes)
		}
	}
	start, _ := obj["start"].(string)
	attrs, isMap := obj["attributes"].(map[string]any)
	// span.event_count makes the number of span events a column.
	evs, _ := obj["events"].([]any)
	set("span.event_count", json.Number(strconv.Itoa(len(evs))))
	set("timestamp", start)
	if s, _ := obj["status"].(string); s == "error" {
		set("severity", "ERROR")
	} else {
		set("severity", "INFO")
	}
	if !isMap {
		if v, ok := obj["attributes"]; ok {
			fields["attributes"] = v
		}
	}
	// Attributes go through their own writer: a literal dotted key beats a
	// nested expansion of the same path (the loser moves to _nested.), while a
	// path that meets one of the span's own fields, has a log level's name, or
	// sits above or beneath another attribute's path, is moved whole to
	// attributes.<key>.
	aw := newPathWriter(map[string]any{}, prefixes)
	aw.parents = map[string]bool{}
	fieldParents := map[string]bool{}
	for k := range fields {
		addParents(fieldParents, k)
	}
	for _, k := range sortedKeys(attrs) {
		// Flatten into a scratch map first: a map-valued attribute expands to
		// dotted keys that can collide with a span key even when k itself
		// does not.
		scratch := newPathWriter(map[string]any{}, prefixes)
		scratch.flatten(k, attrs[k], strings.Contains(k, "."))
		collides := false
		for sk := range scratch.fields {
			// The key itself counts only for the span's own fields:
			// pathWriter settles it for attributes.
			_, own := fields[sk]
			if own || reservedLevel(sk) || fieldParents[sk] || ancestorTaken(fields, sk) || aw.parents[sk] || ancestorTaken(aw.fields, sk) {
				collides = true
				break
			}
		}
		if collides {
			aw.flatten("attributes."+k, attrs[k], strings.Contains(k, "."))
			continue
		}
		// Sorted: a member that loses its name may take another member's.
		for _, sk := range sortedKeys(scratch.fields) {
			aw.put(sk, scratch.fields[sk], scratch.literal[sk])
		}
	}
	// An attribute's new name (attributes. or _nested.) can be one of the
	// span's own fields too. That field keeps it, and the attribute gets a name
	// that no field has, so the others are written first.
	var met []string
	for k, v := range aw.fields {
		if _, own := fields[k]; own {
			met = append(met, k)
		} else {
			fields[k] = v
		}
	}
	sort.Strings(met)
	fw := newPathWriter(fields, prefixes)
	for _, k := range met {
		fw.put(k, aw.fields[k], false)
	}
	// Last, so that no other field's name depends on them: a line can't use a
	// clash to hide or move a field that marks an import or an artifact.
	for _, l := range lost {
		fw.put(l.path, l.v, false)
	}
	normalizeSpanIDs(fields)
	r := Record{Source: SourceOtel, AppKey: AppKey(fields), Fields: fields, Raw: append([]byte(nil), raw...)}
	if t, err := time.Parse(time.RFC3339Nano, start); err == nil {
		r.Time = t
	}
	return r, true
}

// normalizeSpanIDs writes the span's own trace_id, span_id and
// parent_span_id normalized (NormalizeTraceID, NormalizeSpanID), as the
// store's columns hold them (SpanIDs), so a column that has an ID always
// equals its field and the store reads the column in its place. An ID that
// is not a string, or normalizes to "" (empty or all zeros), is left as it
// was; no ID is taken from another field.
func normalizeSpanIDs(fields map[string]any) {
	for k, norm := range map[string]func(string) string{
		"trace_id": NormalizeTraceID, "span_id": NormalizeSpanID, "parent_span_id": NormalizeSpanID,
	} {
		if v, ok := fields[k].(string); ok {
			if n := norm(v); n != "" {
				fields[k] = n
			}
		}
	}
}

// SpanIDs returns a span's normalized trace and span IDs from its own
// trace_id and span_id fields: unlike TraceRef, a span's IDs never come
// from its trace or spanId attributes.
func SpanIDs(fields map[string]any) (traceID, spanID string) {
	t, _ := fields["trace_id"].(string)
	s, _ := fields["span_id"].(string)
	return NormalizeTraceID(t), NormalizeSpanID(s)
}

// spanOwnFields are the span record fields that are not span attributes: the
// span line's own keys, those spanRecord adds and a log level's names, which
// no span record has.
var spanOwnFields = map[string]bool{
	"trace_id": true, "span_id": true, "parent_span_id": true, "name": true, "kind": true,
	"start": true, "end": true, "duration_ms": true, "status": true, "status_message": true,
	"events": true, "links": true, "service.name": true, "loghorn.run.id": true,
	"span.event_count": true, "timestamp": true, "severity": true, "attributes": true,
	severityText: true, severityNumber: true,
}

// IsSpanAttribute reports whether a span record field came from the span's
// attributes. Attributes are flattened to top-level paths, or under
// attributes. when they collide with a span field, or under _nested. when that
// name is taken too. A path under _nested. is what the path it lost is.
func IsSpanAttribute(path string) bool {
	path = lostPath(path)
	if strings.HasPrefix(path, "attributes.") {
		return true
	}
	if spanOwnFields[path] || strings.HasPrefix(path, "otel.resource.") || strings.HasPrefix(path, "otel.scope.") {
		return false
	}
	for _, p := range []string{"events.", "links."} {
		if strings.HasPrefix(path, p) {
			return false
		}
	}
	return true
}

// lostPath is the path that a value named by freeNested lost; any other path is
// returned as it is.
func lostPath(path string) string {
	for {
		rest, ok := strings.CutPrefix(path, NestedPrefix)
		if !ok {
			return path
		}
		if n, after, ok := strings.Cut(rest, "."); ok {
			if _, err := strconv.ParseUint(n, 10, 32); err == nil {
				rest = after
			}
		}
		path = rest
	}
}

// ancestorTaken reports whether an ancestor path of key is a field of m.
func ancestorTaken(m map[string]any, key string) bool {
	key = shallow(key)
	for i := 0; i < len(key); i++ {
		if key[i] == '.' {
			if _, ok := m[key[:i]]; ok {
				return true
			}
		}
	}
	return false
}

// addParents adds every ancestor path of key to parents, so that looking for a
// path beneath another need not read every field: a span may have a hundred
// thousand attributes.
func addParents(parents map[string]bool, key string) {
	key = shallow(key)
	for i := len(key) - 1; i >= 0; i-- {
		if key[i] == '.' {
			if parents[key[:i]] {
				return // and so are the shorter ones
			}
			parents[key[:i]] = true
		}
	}
}

// maxParents is how many of a path's ancestors are looked at, from the root.
// Each look reads the whole ancestor, so a name of 1 MB of dots took half a
// minute. A clash deeper than that only leaves a field beneath another.
const maxParents = 1000

// shallow is key up to and including its dot number maxParents.
func shallow(key string) string {
	n := 0
	for i := 0; i < len(key); i++ {
		if key[i] == '.' {
			if n++; n == maxParents {
				return key[:i+1]
			}
		}
	}
	return key
}
