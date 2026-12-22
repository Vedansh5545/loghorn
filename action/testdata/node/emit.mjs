// Sends one span, one log record and one metric with the OpenTelemetry
// exporters of the protocol named:
//
//   node emit.mjs http|grpc
//
// The exporters get no URL or any other option, so they go where the OTEL_*
// variables say: the action's test is that collect sets those right.
import { DiagConsoleLogger, DiagLogLevel, diag } from '@opentelemetry/api';
import { LoggerProvider, SimpleLogRecordProcessor } from '@opentelemetry/sdk-logs';
import { MeterProvider, PeriodicExportingMetricReader } from '@opentelemetry/sdk-metrics';
import { SimpleSpanProcessor, TracerProvider } from '@opentelemetry/sdk-trace';

const suffix = { http: 'proto', grpc: 'grpc' }[process.argv[2]];
if (!suffix) {
  console.error('usage: node emit.mjs http|grpc');
  process.exit(2);
}

// The SDKs report a failed export only here.
diag.setLogger(new DiagConsoleLogger(), DiagLogLevel.WARN);

const { OTLPTraceExporter } = await import(`@opentelemetry/exporter-trace-otlp-${suffix}`);
const { OTLPLogExporter } = await import(`@opentelemetry/exporter-logs-otlp-${suffix}`);
const { OTLPMetricExporter } = await import(`@opentelemetry/exporter-metrics-otlp-${suffix}`);

const traces = new TracerProvider({
  spanProcessors: [new SimpleSpanProcessor({ exporter: new OTLPTraceExporter() })],
});
const logs = new LoggerProvider({
  processors: [new SimpleLogRecordProcessor({ exporter: new OTLPLogExporter() })],
});
const metrics = new MeterProvider({
  readers: [new PeriodicExportingMetricReader({ exporter: new OTLPMetricExporter() })],
});

traces.getTracer('emit').startSpan('emit').end();
logs.getLogger('emit').emit({ severityText: 'INFO', body: 'emit' });
metrics.getMeter('emit').createCounter('emit.runs').add(1);

// Shutting down sends what is still held.
await Promise.all([traces.shutdown(), logs.shutdown(), metrics.shutdown()]);
