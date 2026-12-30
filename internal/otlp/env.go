package otlp

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// ResourceAttr is one resource attribute loghorn gives a run's child.
type ResourceAttr struct{ Key, Value string }

// NewRunID names one loghorn run: the UTC start time and four random hex
// characters, e.g. 20261119T204012Z-3fa2.
func NewRunID(now time.Time) string {
	var b [2]byte
	_, _ = rand.Read(b[:])
	return now.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:])
}

// ChildEnv returns a copy of environ for a child whose OTLP logs and traces go
// to the receiver at endpoint (http://127.0.0.1:<port>). The logs and traces
// endpoint, protocol and exporter variables are always set, overriding the
// user's. Each variable replaces an
// existing one in place or is appended, so no key appears twice. A generic
// OTEL_EXPORTER_OTLP_ENDPOINT already set (and non-empty) is the user's and is
// kept; OTEL_RESOURCE_ATTRIBUTES gains loghorn.run.id, then each of attrs
// whose key the user's value doesn't already set. Their values are
// percent-encoded (see encodeResourceValue), so an SDK decodes them intact.
//
// With grpc, endpoint is the OTLP/gRPC address: the per-signal endpoints are
// the endpoint itself (no /v1/ path), the protocols are grpc, and the
// per-signal INSECURE variables are true. The generic INSECURE is set only
// when loghorn also sets the generic endpoint, so a user's own (possibly TLS)
// generic collector is not forced to plaintext.
func ChildEnv(environ []string, endpoint, runID string, attrs []ResourceAttr, grpc bool) []string {
	value := map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		// Later duplicates win, as in a process's environment.
		value[k] = v
	}
	set := map[string]string{
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT":   endpoint + "/v1/logs",
		"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL":   "http/protobuf",
		"OTEL_LOGS_EXPORTER":                 "otlp",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": endpoint + "/v1/traces",
		"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL": "http/protobuf",
		"OTEL_TRACES_EXPORTER":               "otlp",
	}
	if grpc {
		set["OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"] = endpoint
		set["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"] = endpoint
		set["OTEL_EXPORTER_OTLP_LOGS_PROTOCOL"] = "grpc"
		set["OTEL_EXPORTER_OTLP_TRACES_PROTOCOL"] = "grpc"
		set["OTEL_EXPORTER_OTLP_LOGS_INSECURE"] = "true"
		set["OTEL_EXPORTER_OTLP_TRACES_INSECURE"] = "true"
	}
	if value["OTEL_EXPORTER_OTLP_ENDPOINT"] == "" {
		set["OTEL_EXPORTER_OTLP_ENDPOINT"] = endpoint
		if grpc {
			set["OTEL_EXPORTER_OTLP_INSECURE"] = "true"
		}
	}
	set["OTEL_RESOURCE_ATTRIBUTES"] = resourceAttributes(value["OTEL_RESOURCE_ATTRIBUTES"], runID, attrs)
	return mergeEnv(environ, set, []string{
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "OTEL_EXPORTER_OTLP_LOGS_PROTOCOL", "OTEL_LOGS_EXPORTER",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "OTEL_TRACES_EXPORTER",
		"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_RESOURCE_ATTRIBUTES",
		"OTEL_EXPORTER_OTLP_LOGS_INSECURE", "OTEL_EXPORTER_OTLP_TRACES_INSECURE", "OTEL_EXPORTER_OTLP_INSECURE",
	}, nil)
}

// CollectEnv returns a copy of environ for a child whose OTLP logs, traces and
// metrics all go to the one receiver at endpoint (http://127.0.0.1:<port>),
// over HTTP or, with grpc, gRPC. Unlike ChildEnv it overrides a generic
// endpoint, protocol and insecure setting the user has, and removes the
// per-signal ones, which would win over them. It also removes the TLS
// certificate and key variables, generic and per signal: an SDK may refuse to
// start an exporter that has them with an http endpoint.
// OTEL_RESOURCE_ATTRIBUTES is as ChildEnv sets it.
func CollectEnv(environ []string, endpoint, runID string, attrs []ResourceAttr, grpc bool) []string {
	protocol := "http/protobuf"
	if grpc {
		protocol = "grpc"
	}
	var user string
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, "OTEL_RESOURCE_ATTRIBUTES="); ok {
			user = v // the last one wins
		}
	}
	set := map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": endpoint,
		"OTEL_EXPORTER_OTLP_PROTOCOL": protocol,
		"OTEL_EXPORTER_OTLP_INSECURE": "true",
		"OTEL_LOGS_EXPORTER":          "otlp",
		"OTEL_TRACES_EXPORTER":        "otlp",
		"OTEL_METRICS_EXPORTER":       "otlp",
		"OTEL_RESOURCE_ATTRIBUTES":    resourceAttributes(user, runID, attrs),
	}
	drop := map[string]bool{}
	for _, name := range []string{"CERTIFICATE", "CLIENT_CERTIFICATE", "CLIENT_KEY"} {
		drop["OTEL_EXPORTER_OTLP_"+name] = true
		for _, signal := range []string{"LOGS", "TRACES", "METRICS"} {
			drop["OTEL_EXPORTER_OTLP_"+signal+"_"+name] = true
		}
	}
	for _, signal := range []string{"LOGS", "TRACES", "METRICS"} {
		for _, name := range []string{"ENDPOINT", "PROTOCOL", "INSECURE"} {
			drop["OTEL_EXPORTER_OTLP_"+signal+"_"+name] = true
		}
	}
	return mergeEnv(environ, set, []string{
		"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_INSECURE",
		"OTEL_LOGS_EXPORTER", "OTEL_TRACES_EXPORTER", "OTEL_METRICS_EXPORTER", "OTEL_RESOURCE_ATTRIBUTES",
	}, drop)
}

// mergeEnv returns environ without the keys in drop and with those in set
// replaced in place, or appended in order, so no key appears twice.
func mergeEnv(environ []string, set map[string]string, order []string, drop map[string]bool) []string {
	out := make([]string, 0, len(environ)+len(order))
	seen := map[string]bool{}
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if seen[k] || drop[k] {
			continue
		}
		seen[k] = true
		if v, ok := set[k]; ok {
			out = append(out, k+"="+v)
		} else {
			out = append(out, kv)
		}
	}
	for _, k := range order {
		if v, ok := set[k]; ok && !seen[k] {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// resourceAttributes is the child's OTEL_RESOURCE_ATTRIBUTES: the user's
// value, loghorn.run.id, then each of attrs whose key user doesn't set.
func resourceAttributes(user, runID string, attrs []ResourceAttr) string {
	res := "loghorn.run.id=" + runID
	if user != "" {
		res = user + "," + res
	}
	has := map[string]bool{}
	for k := range ParseResourceAttrs(user) {
		has[k] = true
	}
	for _, a := range attrs {
		if has[a.Key] {
			continue
		}
		has[a.Key] = true
		res += "," + a.Key + "=" + encodeResourceValue(a.Value)
	}
	return res
}

// ParseResourceAttrs returns the attributes an OTEL_RESOURCE_ATTRIBUTES value
// sets, keys and values trimmed and values percent-decoded (a value that
// doesn't decode is kept as written). The last entry for a key wins, as in
// the SDKs; a key set to "" is present with an empty value.
func ParseResourceAttrs(v string) map[string]string {
	attrs := map[string]string{}
	for _, kv := range strings.Split(v, ",") {
		k, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		if d, err := url.PathUnescape(val); err == nil {
			val = d
		}
		attrs[strings.TrimSpace(k)] = val
	}
	return attrs
}

// encodeResourceValue percent-encodes v for OTEL_RESOURCE_ATTRIBUTES: '%', '='
// and every byte that a W3C baggage value can't hold (a control, a space, '"',
// ',', ';', '\\', anything above 0x7E). SDKs decode it, and some drop the whole
// variable over a raw one.
func encodeResourceValue(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c < 0x21 || c > 0x7E || strings.IndexByte(`%,=";\`, c) >= 0 {
			fmt.Fprintf(&b, "%%%02X", c)
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}
