package otlp

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// OTLP/JSON is protojson except that trace and span IDs are hex, not base64.
// Both directions find the ID fields by their place in the request, never by
// key name alone: an attribute may be called traceId too.

// MarshalJSON encodes an export logs, traces or metrics request as one line of
// OTLP/JSON, with no newline.
func MarshalJSON(req proto.Message) ([]byte, error) {
	walk, err := idWalker(req)
	if err != nil {
		return nil, err
	}
	body, err := protojson.MarshalOptions{UseEnumNumbers: true}.Marshal(req)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	walk(doc, base64ToHex)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// UnmarshalJSON decodes one OTLP/JSON export request into req, dropping unknown
// fields.
func UnmarshalJSON(body []byte, req proto.Message) error {
	walk, err := idWalker(req)
	if err != nil {
		return err
	}
	return unmarshal(body, true, req, func(doc map[string]any) { walk(doc, hexToBase64) })
}

// CountRecords returns the number of log records, spans or metric data points
// in an export request.
func CountRecords(req proto.Message) int {
	n := 0
	switch r := req.(type) {
	case *collogspb.ExportLogsServiceRequest:
		for _, rl := range r.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				n += len(sl.GetLogRecords())
			}
		}
	case *coltracepb.ExportTraceServiceRequest:
		for _, rs := range r.GetResourceSpans() {
			for _, ss := range rs.GetScopeSpans() {
				n += len(ss.GetSpans())
			}
		}
	case *colmetricspb.ExportMetricsServiceRequest:
		for _, rm := range r.GetResourceMetrics() {
			for _, sm := range rm.GetScopeMetrics() {
				for _, m := range sm.GetMetrics() {
					// A metric has one kind; the getters of the others are empty.
					n += len(m.GetGauge().GetDataPoints()) +
						len(m.GetSum().GetDataPoints()) +
						len(m.GetHistogram().GetDataPoints()) +
						len(m.GetExponentialHistogram().GetDataPoints()) +
						len(m.GetSummary().GetDataPoints())
				}
			}
		}
	}
	return n
}

// unmarshal decodes a protobuf or OTLP/JSON body into m. pre, when non-nil,
// rewrites the JSON document first.
func unmarshal(body []byte, isJSON bool, m proto.Message, pre func(map[string]any)) error {
	if !isJSON {
		return proto.Unmarshal(body, m)
	}
	if pre != nil {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil {
			return err
		}
		pre(doc)
		var err error
		if body, err = json.Marshal(doc); err != nil {
			return err
		}
	}
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(body, m)
}

// idRewrite rewrites the ID at m[key], want characters long in hex.
type idRewrite func(m map[string]any, key string, want int)

// idWalker returns the function that calls an idRewrite on every ID field of a
// document of req's type.
func idWalker(req proto.Message) (func(map[string]any, idRewrite), error) {
	switch req.(type) {
	case *collogspb.ExportLogsServiceRequest:
		return walkLogIDs, nil
	case *coltracepb.ExportTraceServiceRequest:
		return walkSpanIDs, nil
	case *colmetricspb.ExportMetricsServiceRequest:
		return walkMetricIDs, nil
	}
	return nil, fmt.Errorf("otlp: %T is not an export request", req)
}

// eachObject calls f for every object in the JSON array v.
func eachObject(v any, f func(map[string]any)) {
	arr, _ := v.([]any)
	for _, e := range arr {
		if m, ok := e.(map[string]any); ok {
			f(m)
		}
	}
}

// The OTLP/JSON id rewrites below turn the hex the spec uses into the base64
// protojson expects for a bytes field; protojson would otherwise decode a
// 32-char hex string as base64 without error and produce a wrong id.

// hexToBase64 rewrites m[key] from hex to base64 when it is a hex string of
// exactly want characters, and leaves it alone otherwise. A shorter
// one would be read as base64, so IDs in test fixtures need their full length.
func hexToBase64(m map[string]any, key string, want int) {
	s, ok := m[key].(string)
	if !ok || len(s) != want {
		return
	}
	if b, err := hex.DecodeString(s); err == nil {
		m[key] = base64.StdEncoding.EncodeToString(b)
	}
}

// base64ToHex rewrites m[key], an ID as protojson writes it, to lowercase hex.
// It takes any length, so a malformed ID stays visible as the bytes it was.
func base64ToHex(m map[string]any, key string, _ int) {
	s, ok := m[key].(string)
	if !ok {
		return
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		m[key] = hex.EncodeToString(b)
	}
}

// fixHexIDs rewrites the traceId/spanId of every log record.
func fixHexIDs(doc map[string]any) { walkLogIDs(doc, hexToBase64) }

// fixSpanHexIDs rewrites every span's traceId, spanId and parentSpanId, and
// each of its links' traceId and spanId.
func fixSpanHexIDs(doc map[string]any) { walkSpanIDs(doc, hexToBase64) }

func walkLogIDs(doc map[string]any, f idRewrite) {
	eachObject(doc["resourceLogs"], func(rl map[string]any) {
		eachObject(rl["scopeLogs"], func(sl map[string]any) {
			eachObject(sl["logRecords"], func(lr map[string]any) {
				f(lr, "traceId", 32)
				f(lr, "spanId", 16)
			})
		})
	})
}

func walkSpanIDs(doc map[string]any, f idRewrite) {
	eachObject(doc["resourceSpans"], func(rs map[string]any) {
		eachObject(rs["scopeSpans"], func(ss map[string]any) {
			eachObject(ss["spans"], func(sp map[string]any) {
				f(sp, "traceId", 32)
				f(sp, "spanId", 16)
				f(sp, "parentSpanId", 16)
				eachObject(sp["links"], func(ln map[string]any) {
					f(ln, "traceId", 32)
					f(ln, "spanId", 16)
				})
			})
		})
	})
}

// walkMetricIDs visits the exemplars, the only part of a metric that has IDs.
func walkMetricIDs(doc map[string]any, f idRewrite) {
	eachObject(doc["resourceMetrics"], func(rm map[string]any) {
		eachObject(rm["scopeMetrics"], func(sm map[string]any) {
			eachObject(sm["metrics"], func(m map[string]any) {
				for _, kind := range []string{"gauge", "sum", "histogram", "exponentialHistogram"} {
					data, _ := m[kind].(map[string]any)
					eachObject(data["dataPoints"], func(dp map[string]any) {
						eachObject(dp["exemplars"], func(ex map[string]any) {
							f(ex, "traceId", 32)
							f(ex, "spanId", 16)
						})
					})
				}
			})
		})
	})
}
