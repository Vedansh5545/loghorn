package otlp

import (
	"strings"
	"testing"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

var (
	jsonTraceID = []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	jsonSpanID  = []byte{1, 2, 3, 4, 5, 6, 7, 8}
)

func jsonAttr(key string, v *commonpb.AnyValue) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: key, Value: v}
}

func jsonString(s string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: s}}
}

func jsonBytes(b []byte) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: b}}
}

func jsonAttrs() []*commonpb.KeyValue {
	return []*commonpb.KeyValue{
		jsonAttr("n", &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 42}}),
		jsonAttr("b", jsonBytes([]byte{1, 2, 3})),
		jsonAttr("s", jsonString("a<b")),
	}
}

func jsonLogs(attrs []*commonpb.KeyValue) *collogspb.ExportLogsServiceRequest {
	return &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
			TraceId:        jsonTraceID,
			SpanId:         jsonSpanID,
			Attributes:     attrs,
		}}}},
	}}}
}

func jsonTraces(attrs []*commonpb.KeyValue) *coltracepb.ExportTraceServiceRequest {
	return &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId:      jsonTraceID,
			SpanId:       jsonSpanID,
			ParentSpanId: jsonSpanID,
			Kind:         tracepb.Span_SPAN_KIND_SERVER,
			Attributes:   attrs,
			Links:        []*tracepb.Span_Link{{TraceId: jsonTraceID, SpanId: jsonSpanID}},
		}}}},
	}}}
}

func jsonMetrics(attrs []*commonpb.KeyValue) *colmetricspb.ExportMetricsServiceRequest {
	ex := func() []*metricspb.Exemplar {
		return []*metricspb.Exemplar{{TraceId: jsonTraceID, SpanId: jsonSpanID, FilteredAttributes: attrs}}
	}
	return &colmetricspb.ExportMetricsServiceRequest{ResourceMetrics: []*metricspb.ResourceMetrics{{
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			{Name: "g", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{
				DataPoints: []*metricspb.NumberDataPoint{{Exemplars: ex()}}}}},
			{Name: "s", Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{
				DataPoints: []*metricspb.NumberDataPoint{{Exemplars: ex()}}}}},
			{Name: "h", Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{
				DataPoints: []*metricspb.HistogramDataPoint{{Exemplars: ex()}}}}},
			{Name: "e", Data: &metricspb.Metric_ExponentialHistogram{ExponentialHistogram: &metricspb.ExponentialHistogram{
				DataPoints: []*metricspb.ExponentialHistogramDataPoint{{Exemplars: ex()}}}}},
		}}},
	}}}
}

func TestMarshalJSONRoundTrip(t *testing.T) {
	for name, want := range map[string]proto.Message{
		"logs":    jsonLogs(jsonAttrs()),
		"traces":  jsonTraces(jsonAttrs()),
		"metrics": jsonMetrics(jsonAttrs()),
	} {
		t.Run(name, func(t *testing.T) {
			b, err := MarshalJSON(want)
			if err != nil {
				t.Fatal(err)
			}
			got := want.ProtoReflect().New().Interface()
			if err := UnmarshalJSON(b, got); err != nil {
				t.Fatal(err)
			}
			if !proto.Equal(got, want) {
				t.Errorf("round trip changed the request:\n got %v\nwant %v", got, want)
			}
		})
	}
}

func TestMarshalJSONShape(t *testing.T) {
	const (
		hexTrace = `"traceId":"0102030405060708090a0b0c0d0e0f10"`
		hexSpan  = `"spanId":"0102030405060708"`
	)
	for name, c := range map[string]struct {
		req  proto.Message
		ids  int // traceId and spanId pairs
		want []string
	}{
		"logs": {jsonLogs(jsonAttrs()), 1, []string{`"severityNumber":9`}},
		"traces": {jsonTraces(jsonAttrs()), 2, []string{
			`"kind":2`, `"parentSpanId":"0102030405060708"`}},
		"metrics": {jsonMetrics(jsonAttrs()), 4, nil},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := MarshalJSON(c.req)
			if err != nil {
				t.Fatal(err)
			}
			got := string(b)
			if strings.Contains(got, "\n") {
				t.Errorf("output has a newline: %q", got)
			}
			for _, s := range []string{hexTrace, hexSpan} {
				if n := strings.Count(got, s); n != c.ids {
					t.Errorf("%s appears %d times, want %d in %s", s, n, c.ids, got)
				}
			}
			for _, s := range append(c.want, `"intValue":"42"`, `"a<b"`) {
				if !strings.Contains(got, s) {
					t.Errorf("missing %s in %s", s, got)
				}
			}
		})
	}
}

func TestMarshalJSONLeavesAttributes(t *testing.T) {
	// Keys and bytes that look like ID fields: 16 bytes under traceId would be
	// a valid base64 trace id if rewritten by key name.
	attrs := []*commonpb.KeyValue{
		jsonAttr("traceId", jsonString("AQIDBAUGBwgJCgsMDQ4PEA==")),
		jsonAttr("spanId", jsonString("AQIDBAUGBwg=")),
		jsonAttr("kv", &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{
			Values: []*commonpb.KeyValue{jsonAttr("traceId", jsonString("AQIDBAUGBwgJCgsMDQ4PEA=="))},
		}}}),
		jsonAttr("raw", jsonBytes([]byte{1, 2, 3})),
	}
	for name, req := range map[string]proto.Message{
		"logs":    jsonLogs(attrs),
		"traces":  jsonTraces(attrs),
		"metrics": jsonMetrics(attrs),
	} {
		t.Run(name, func(t *testing.T) {
			b, err := MarshalJSON(req)
			if err != nil {
				t.Fatal(err)
			}
			got := req.ProtoReflect().New().Interface()
			if err := UnmarshalJSON(b, got); err != nil {
				t.Fatal(err)
			}
			if !proto.Equal(got, req) {
				t.Errorf("round trip changed the request: %s", b)
			}
			for _, s := range []string{`"AQIDBAUGBwgJCgsMDQ4PEA=="`, `"AQIDBAUGBwg="`, `"bytesValue":"AQID"`} {
				if !strings.Contains(string(b), s) {
					t.Errorf("missing %s in %s", s, b)
				}
			}
		})
	}
}

func TestJSONOtherTypes(t *testing.T) {
	other := &commonpb.AnyValue{}
	if _, err := MarshalJSON(other); err == nil {
		t.Error("MarshalJSON accepted an AnyValue")
	}
	if err := UnmarshalJSON([]byte(`{}`), other); err == nil {
		t.Error("UnmarshalJSON accepted an AnyValue")
	}
}

func TestCountRecords(t *testing.T) {
	logs := &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{}, {}}}},
	}}}
	traces := &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{}, {}}}, {Spans: []*tracepb.Span{{}}}},
	}}}
	metrics := &colmetricspb.ExportMetricsServiceRequest{ResourceMetrics: []*metricspb.ResourceMetrics{{
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			{Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{{}, {}}}}},
			{Data: &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{DataPoints: []*metricspb.HistogramDataPoint{{}}}}},
		}}},
	}}}
	allKinds := &colmetricspb.ExportMetricsServiceRequest{ResourceMetrics: []*metricspb.ResourceMetrics{{
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{
			{Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{DataPoints: []*metricspb.NumberDataPoint{{}}}}},
			{Data: &metricspb.Metric_ExponentialHistogram{ExponentialHistogram: &metricspb.ExponentialHistogram{
				DataPoints: []*metricspb.ExponentialHistogramDataPoint{{}}}}},
			{Data: &metricspb.Metric_Summary{Summary: &metricspb.Summary{DataPoints: []*metricspb.SummaryDataPoint{{}}}}},
		}}},
	}}}
	for name, c := range map[string]struct {
		req  proto.Message
		want int
	}{
		"logs":    {logs, 2},
		"traces":  {traces, 3},
		"metrics": {metrics, 3},
		"kinds":   {allKinds, 3},
		"empty":   {&collogspb.ExportLogsServiceRequest{}, 0},
	} {
		if got := CountRecords(c.req); got != c.want {
			t.Errorf("%s: CountRecords = %d, want %d", name, got, c.want)
		}
	}
}
