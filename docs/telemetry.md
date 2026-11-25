# OpenTelemetry

The control plane can export traces, metrics and logs over OTLP/HTTP to any
OpenTelemetry Collector or compatible backend (Jaeger, Tempo, Prometheus,
Grafana Cloud, Honeycomb, Datadog). Export is **off by default**: with
`OPENBASE_OTEL_ENDPOINT` unset, no exporter is created, nothing is sent, and the
instrumentation is no-op.

## Turning it on

```sh
OPENBASE_OTEL_ENDPOINT=http://otel-collector:4318
OPENBASE_OTEL_SIGNALS=traces,metrics,logs
```

| Variable | Default | Meaning and example |
| --- | --- | --- |
| `OPENBASE_OTEL_ENDPOINT` | Unset (off) | Collector base URL, `http` or `https`. Signals are posted to `/v1/traces`, `/v1/metrics` and `/v1/logs` under it, e.g. `https://otlp.example.org:4318`. |
| `OPENBASE_OTEL_PROTOCOL` | `http/protobuf` | The only supported protocol. `grpc` is refused at startup. |
| `OPENBASE_OTEL_HEADERS` | Unset | Comma-separated `key=value` pairs sent with every export, values percent-encoded, e.g. `Authorization=Bearer%20abc123`. Treat it as a secret; errors never echo values. |
| `OPENBASE_OTEL_SERVICE_NAME` | `openbase` | `service.name` resource attribute. |
| `OPENBASE_OTEL_SAMPLE_RATIO` | `1` | Share of new traces kept, `0` to `1`. Requests that arrive with a sampled `traceparent` follow the caller's decision. |
| `OPENBASE_OTEL_RESOURCE_ATTRIBUTES` | Unset | Extra resource attributes, `key=value` pairs, e.g. `deployment.environment.name=prod,service.instance.id=cp-1`. |
| `OPENBASE_OTEL_SIGNALS` | `traces,metrics` | Which signals to export: any of `traces`, `metrics`, `logs`. |
| `OPENBASE_OTEL_METRIC_INTERVAL` | `30s` | Metric export interval, at least `1s`. |

Exports are gzip-compressed, time out after 10 seconds and are batched in
memory with bounded queues: a slow or unreachable collector drops data rather
than slowing sessions. Export failures are logged at most once a minute
(`OpenTelemetry export failed`). On shutdown the control plane flushes for up
to 5 seconds.

### Environment variables the SDK does not read

All exporter, sampler, resource, batch and limit settings are passed to the
OpenTelemetry SDK explicitly, so the standard `OTEL_*` variables
(`OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_SERVICE_NAME`, `OTEL_TRACES_SAMPLER`,
`OTEL_RESOURCE_ATTRIBUTES` and the rest) have **no effect**; a test checks this.
Two exceptions remain:

- `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` apply to exports, as to any Go HTTP client.
- `OTEL_GO_X_*` experimental feature flags are read by the SDK itself and cannot be turned off. Leave them unset.

## Traces

A session create produces one trace, even though the browser starts in a
background worker after the API has answered:

```
POST /v1/sessions                  (HTTP server span, otelhttp)
└─ session.create                  admission, until the response
   ├─ session.start                worker: sandbox start
   │  └─ runtime.docker.start      or runtime.kubernetes.start
   └─ session.ready                runtime started → agent healthy
gateway.connect                    each CDP client connection, own trace,
                                   linked to session.create
```

- `session.create` carries `openbase.session.id` and `openbase.create.outcome`
  (`created`, `replayed` for an idempotent retry, `capacity`, `start_failed`,
  `canceled`, `error`).
- `session.ready` ends with an error status naming the final status and reason
  (for example `ERROR browser_start_failed`) when the browser never became ready.
- `gateway.connect` is a server span that continues a `traceparent` sent by the
  client (Playwright and Puppeteer can send one), with `openbase.cdp.target`
  (`page` or `browser`) and the response status. It ends when the upgrade
  succeeds (`101`) or is refused. Its link to `session.create` is kept in memory
  while the session is live on this control plane, so a connection after a
  control-plane restart has no link.
- Every other REST route gets an HTTP server span named by its route pattern,
  e.g. `GET /v1/sessions/{id}`. Health probes (`/healthz`, `/readyz`) and
  WebSocket upgrades are not traced by the HTTP layer.
- Incoming `traceparent` and `baggage` headers are honoured (W3C Trace Context).
- With the Docker runtime, the Docker Engine client's own HTTP spans
  (`POST /v1.52/containers/create` and so on) appear under
  `runtime.docker.start`; their names include container IDs.

Session IDs appear only as span attributes, never as metric attributes.

## Metrics

| Metric | Kind | Unit | Attributes |
| --- | --- | --- | --- |
| `openbase.sessions.created` | counter | `{session}` | `outcome` |
| `openbase.sessions.ended` | counter | `{session}` | `status` (`COMPLETED`, `ERROR`, `TIMED_OUT`), `reason` (`none` or the failure reason) |
| `openbase.sessions.active` | gauge | `{session}` | none: RUNNING sessions this control plane owns |
| `openbase.sessions.pending` | gauge | `{session}` | none: PENDING sessions this control plane owns |
| `openbase.session.create.duration` | histogram | `s` | `path`: `cold`, `warm` or `bypass` |
| `openbase.runtime.start.duration` | histogram | `s` | `runtime` (`docker`, `kubernetes`), `outcome` (`ok`, `error`) |
| `openbase.gateway.connections` | up-down counter | `{connection}` | none: open CDP client connections |
| `openbase.errors` | counter | `{error}` | `component` (`session`, `runtime`, `gateway`, …), `reason` |
| `openbase.egress.blocked` | counter | `{request}` | `reason` |
| `http.server.request.duration` and friends | histogram | `s` | OpenTelemetry HTTP semantic conventions; `http.route` is the route pattern |

The create latency is measured from the API request to the admitted session,
only for successful creates. Latency buckets run from 25 ms to 60 s.
`openbase.egress.blocked` is recorded by code that calls
`telemetry.RecordEgressBlock`; the egress proxy runs in the session agent,
which does not export telemetry (see below). Histograms carry trace exemplars
when the measurement happened inside a sampled span.

In Prometheus (through its OTLP receiver or the Collector's Prometheus exporter)
the names become `openbase_sessions_created_total`,
`openbase_session_create_duration_seconds_bucket` and so on.

## Logs

The control plane's JSON log lines gain `trace_id` and `span_id` when they are
written with a context that carries a span. A line without one that names a
session (`session_id`) live on this control plane gets the IDs of that
session's `session.create` span, so session logs from background workers join
the session's trace in any backend. With
`logs` in `OPENBASE_OTEL_SIGNALS` the same records are also exported over OTLP
(stdout logging is unchanged).

## What is not instrumented

The session agent inside the browser sandbox does not export telemetry. Session
networks deny the browser and agent every private address on purpose, which
includes a collector; opening a path would weaken the sandbox for a modest gain.
The control plane already sees the agent's start, health and exit.

## Local stack: Collector, Jaeger, Prometheus, Grafana

`deploy/compose/telemetry.yml` adds a Collector (0.166.0), Jaeger (2.23.0),
Prometheus (v3.16.0, OTLP receiver on) and Grafana (13.2.7, both data sources
provisioned) to the single-node install and points the control plane at the
Collector:

```sh
cd deploy/compose
docker compose -f docker-compose.yml -f telemetry.yml up -d --wait
```

Every port is bound to `127.0.0.1` and can be moved with `OTEL_COLLECTOR_PORT`
(4318), `JAEGER_PORT` (16686), `PROMETHEUS_PORT` (9090) and `GRAFANA_PORT`
(3000). Grafana's first login is `admin`/`admin`. The Collector's logs pipeline
prints to its own output; send it to Loki or another log store in production.
This stack is for development and evaluation, not a hardened deployment.

## Kubernetes

The Helm chart's `telemetry` values set the variables above; credentials go in
a Secret named by `telemetry.headersSecret`:

```yaml
telemetry:
  endpoint: http://otel-collector.observability:4318
  signals: [traces, metrics, logs]
  resourceAttributes: {deployment.environment.name: prod}
  headersSecret: {name: otel-auth, key: headers}
```

The chart always adds `k8s.namespace.name` and `k8s.pod.name`. Its
NetworkPolicy restricts ingress only, so the control plane can reach a
collector in another namespace.

The operator has no dedicated telemetry fields: set the same variables through
`spec.env`, which is passed to the control-plane container and overrides any
variable the operator sets itself:

```yaml
apiVersion: openbase.afterfault.dev/v1alpha1
kind: OpenBase
spec:
  env:
    - {name: OPENBASE_OTEL_ENDPOINT, value: http://otel-collector.observability:4318}
    - name: OPENBASE_OTEL_HEADERS
      valueFrom: {secretKeyRef: {name: otel-auth, key: headers}}
```
