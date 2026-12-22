// Package obs is what the hub tells its operator about itself: structured
// logs, Prometheus metrics, health and readiness, and traces when asked for.
//
// Nothing here records a credential. A log line and a span name the
// operation of the contract and the status, never a header, a cookie, a
// query string or a path as the caller typed it: a path can hold a value
// typed in the place of an id, and the query of the sign-in callback holds
// the authorization code.
package obs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// NewLogger returns a logger that writes one JSON object per line.
func NewLogger(w io.Writer, level string) (*slog.Logger, error) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(level)); err != nil {
		return nil, fmt.Errorf("log level %q: use debug, info, warn or error", level)
	}
	return slog.New(requestHandler{slog.NewJSONHandler(w, &slog.HandlerOptions{Level: l})}), nil
}

// requestHandler adds the id of the request to every line logged with the
// request's context.
type requestHandler struct{ slog.Handler }

func (h requestHandler) Handle(ctx context.Context, r slog.Record) error {
	if info := infoOf(ctx); info != nil {
		r.AddAttrs(slog.String("requestId", info.ID))
	}
	return h.Handler.Handle(ctx, r)
}

func (h requestHandler) WithAttrs(a []slog.Attr) slog.Handler {
	return requestHandler{h.Handler.WithAttrs(a)}
}

func (h requestHandler) WithGroup(name string) slog.Handler {
	return requestHandler{h.Handler.WithGroup(name)}
}

// ---------------------------------------------------------------------------
// Metrics

// Metrics are the hub's own metrics, in a registry of their own.
type Metrics struct {
	Registry *prometheus.Registry

	requests       *prometheus.CounterVec
	duration       *prometheus.HistogramVec
	authRefused    *prometheus.CounterVec
	authDenied     *prometheus.CounterVec
	linkRefused    *prometheus.CounterVec
	auditFailures  prometheus.Counter
	operations     *prometheus.CounterVec
	leader         *prometheus.GaugeVec
	streams        prometheus.Gauge
	storeReachable prometheus.Gauge
	writerWait     prometheus.Histogram
	commit         prometheus.Histogram
	gateWait       prometheus.Histogram
	gateHeld       prometheus.Histogram
}

// NewMetrics returns the metrics of a hub of the given version.
func NewMetrics(version string) *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{
		Registry: reg,
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "minosd_http_requests_total", Help: "Requests answered, by operation of the API (or the part of the hub that answered), method (GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS or other) and status.",
		}, []string{"operation", "method", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "minosd_http_request_duration_seconds", Help: "Time to answer a request, by operation. The event stream is not counted.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
		}, []string{"operation"}),
		authRefused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "minosd_auth_refused_total", Help: "Credentials and sign-ins that were refused, by kind.",
		}, []string{"kind"}),
		authDenied: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "minosd_auth_denied_total", Help: "Calls a valid credential did not allow, by operation.",
		}, []string{"operation"}),
		linkRefused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "minosd_link_refused_total", Help: "Connections and requests of agents that the link refused, by reason: handshake (no agent certificate of the hub's CA, or no TLS 1.3), certificate (no longer valid on an open connection), unknown (no record of the binding), revoked (detached or attached again), unavailable (the record could not be read).",
		}, []string{"reason"}),
		auditFailures: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "minosd_audit_write_failures_total", Help: "Audit entries that could not be written. Any value above zero needs attention.",
		}),
		operations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "minosd_operations_finished_total", Help: "Long-running operations that finished, by kind and final state.",
		}, []string{"kind", "state"}),
		leader: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "minosd_leader", Help: "1 while this replica runs the named singleton job.",
		}, []string{"job"}),
		streams: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "minosd_event_streams", Help: "Event streams open now.",
		}),
		storeReachable: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "minosd_store_up", Help: "1 when the store answered this scrape, 0 when it did not within 2 seconds or the hub is still starting.",
		}),
		writerWait: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "minosd_store_writer_wait_duration_seconds", Help: "Time a write waited for the store's one writer, from asking to write to its transaction begun. Writes take turns: a p95 above 0.05 is where the hub's writes start to queue.",
			Buckets: storeBuckets,
		}),
		commit: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "minosd_store_commit_duration_seconds", Help: "Time a write transaction held the store's one writer, from its begin to its commit returned. Transactions rolled back by the hub before the commit are not counted.",
			Buckets: storeBuckets,
		}),
		gateWait: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "minosd_link_publication_gate_wait_seconds", Help: "Time a snapshot's publication waited for its turn to derive and write the cluster's view, from asking to holding it, or to giving up when its request ended. The hub publishes one snapshot at a time: a p95 above 1 is where the queue of publications is about a second long.",
			Buckets: gateBuckets,
		}),
		gateHeld: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "minosd_link_publication_gate_held_seconds", Help: "Time a snapshot's publication held its turn, deriving the cluster's view and writing it, whatever it came to: published, refused or failed.",
			Buckets: gateBuckets,
		}),
	}
	info := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "minosd_build_info", Help: "The version of the hub.", ConstLabels: prometheus.Labels{"version": version},
	})
	info.Set(1)
	reg.MustRegister(m.requests, m.duration, m.authRefused, m.authDenied, m.linkRefused, m.auditFailures, m.operations, m.leader, m.streams, m.storeReachable, m.writerWait, m.commit, m.gateWait, m.gateHeld, info,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

func (m *Metrics) AuthRefused(kind string)     { m.authRefused.WithLabelValues(kind).Inc() }
func (m *Metrics) AuthDenied(operation string) { m.authDenied.WithLabelValues(operation).Inc() }
func (m *Metrics) AuditFailure()               { m.auditFailures.Inc() }

// LinkRefused counts a refusal of the agent link. LinkRefusals makes the
// series of each reason exist from the start, at zero.
func (m *Metrics) LinkRefused(reason string) { m.linkRefused.WithLabelValues(reason).Inc() }
func (m *Metrics) LinkRefusals(reasons ...string) {
	for _, r := range reasons {
		m.linkRefused.WithLabelValues(r)
	}
}

func (m *Metrics) OperationFinished(kind, state string) {
	m.operations.WithLabelValues(kind, state).Inc()
}

// Leader records whether this replica runs a singleton job.
func (m *Metrics) Leader(job string, is bool) {
	v := 0.0
	if is {
		v = 1
	}
	m.leader.WithLabelValues(job).Set(v)
}

// storeBuckets resolve the store's times from half a millisecond, about a
// durable commit on a Linux disk, to seconds.
var storeBuckets = []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5}

// WriterWaited records how long a write waited for the store's writer.
func (m *Metrics) WriterWaited(d time.Duration) { m.writerWait.Observe(d.Seconds()) }

// Committed records how long a write transaction held the store's writer.
func (m *Metrics) Committed(d time.Duration) { m.commit.Observe(d.Seconds()) }

// gateBuckets resolve the publication's turn from half a millisecond, a
// small cluster's view, to the half minute an agent's call may last.
var gateBuckets = []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}

// LinkGateWaited records how long a publication waited for its turn.
func (m *Metrics) LinkGateWaited(d time.Duration) { m.gateWait.Observe(d.Seconds()) }

// LinkGateHeld records how long a publication held its turn.
func (m *Metrics) LinkGateHeld(d time.Duration) { m.gateHeld.Observe(d.Seconds()) }

// Handler serves the metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}

// ---------------------------------------------------------------------------
// Traces

// Tracing is the hub's tracer and how to stop it.
type Tracing struct {
	Tracer   trace.Tracer
	Shutdown func(context.Context) error
}

// NewTracing returns a tracer that exports spans over OTLP/HTTP to endpoint,
// or one that records nothing when endpoint is empty, which is the default.
func NewTracing(ctx context.Context, endpoint, version string) (*Tracing, error) {
	if endpoint == "" {
		return &Tracing{Tracer: noop.NewTracerProvider().Tracer("minosd"), Shutdown: func(context.Context) error { return nil }}, nil
	}
	if !strings.HasPrefix(endpoint, "https://") && !strings.HasPrefix(endpoint, "http://") {
		return nil, errors.New("the OTLP endpoint must be an http or https URL")
	}
	exp, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(endpoint))
	if err != nil {
		return nil, fmt.Errorf("OTLP exporter: %w", err)
	}
	res := resource.NewSchemaless(attribute.String("service.name", "minosd"), attribute.String("service.version", version))
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
	return &Tracing{Tracer: tp.Tracer("minosd"), Shutdown: tp.Shutdown}, nil
}

// ---------------------------------------------------------------------------
// The HTTP middleware

// RequestInfo is what the hub learns about a request while it handles it.
type RequestInfo struct {
	// ID is the id the hub gave the request.
	ID string

	operation atomic.Pointer[string]
	streams   prometheus.Gauge
	streaming atomic.Bool
}

type infoKey struct{}

func infoOf(ctx context.Context) *RequestInfo {
	info, _ := ctx.Value(infoKey{}).(*RequestInfo)
	return info
}

// RequestID returns the id of the request, or "".
func RequestID(ctx context.Context) string {
	if info := infoOf(ctx); info != nil {
		return info.ID
	}
	return ""
}

// SetOperation names what the request turned out to be: an operation of the
// contract, or a part of the hub. The name must come from the hub's code,
// never from the request.
func SetOperation(ctx context.Context, name string) {
	if info := infoOf(ctx); info != nil {
		info.operation.Store(&name)
		// An event stream stays open; it is counted while it is.
		if name == streamOperation && info.streams != nil && info.streaming.CompareAndSwap(false, true) {
			info.streams.Inc()
		}
	}
}

func newRequestID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	return hex.EncodeToString(b)
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// unnamed is the operation of a request that was refused before the hub
// knew what it was: no credential, no such path, not the contract's shape.
const unnamed = "none"

// streamOperation is the one operation whose requests last as long as the
// client stays.
const streamOperation = "streamEvents"

// methodLabel returns the method of a request as a label value. The method
// is whatever token the caller sent, and it is seen before any credential:
// only the methods HTTP defines for a resource are named, and anything else
// is "other", so that a caller cannot make label values.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	}
	return "other"
}

// Middleware gives every request an id, counts and times it, logs one line
// for it and, when tracing is on, records one span.
func Middleware(log *slog.Logger, m *Metrics, t *Tracing, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		info := &RequestInfo{ID: newRequestID(), streams: m.streams}
		ctx := context.WithValue(r.Context(), infoKey{}, info)
		method := methodLabel(r.Method)
		ctx, span := t.Tracer.Start(ctx, method, trace.WithSpanKind(trace.SpanKindServer))
		sw := &statusWriter{ResponseWriter: w}

		defer func() {
			if info.streaming.Load() {
				m.streams.Dec()
			}
			operation := unnamed
			if op := info.operation.Load(); op != nil {
				operation = *op
			}
			status := sw.status
			if rec := recover(); rec != nil {
				// A handler that panics has answered nothing, or part
				// of an answer. What it panicked with may quote the
				// request, so only its type is logged.
				log.ErrorContext(ctx, "handler panicked", "operation", operation, "panic", fmt.Sprintf("%T", rec))
				if status == 0 {
					status = http.StatusInternalServerError
					w.Header().Set("Content-Type", "application/problem+json")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `{"status":500,"title":"Internal Server Error","detail":"internal error"}`+"\n")
				}
			}
			if status == 0 {
				status = http.StatusOK
			}
			elapsed := time.Since(start)
			m.requests.WithLabelValues(operation, method, strconv.Itoa(status)).Inc()
			if operation != streamOperation {
				m.duration.WithLabelValues(operation).Observe(elapsed.Seconds())
			}
			span.SetName(method + " " + operation)
			span.SetAttributes(attribute.String("http.request.method", method), attribute.Int("http.response.status_code", status),
				attribute.String("minosd.operation", operation), attribute.String("minosd.request_id", info.ID))
			if status >= 500 {
				span.SetStatus(codes.Error, http.StatusText(status))
			}
			span.End()
			level := slog.LevelInfo
			if status >= 500 {
				level = slog.LevelError
			}
			log.Log(ctx, level, "request", "operation", operation, "method", method, "status", status, "durationMs", elapsed.Milliseconds())
		}()
		next.ServeHTTP(sw, r.WithContext(ctx))
	})
}

// ---------------------------------------------------------------------------
// Health

// storeAnswers is how long a probe or a scrape waits for the store.
const storeAnswers = 2 * time.Second

// Health answers the two probes. Live is true while the process runs; Ready
// while it can serve: its start is done (Serving was called), the store
// answers and the hub is not shutting down.
type Health struct {
	serving  atomic.Bool
	draining atomic.Bool
	check    func(context.Context) error
	m        *Metrics
	log      *slog.Logger
}

// NewHealth returns the probes; check reports whether the hub can serve.
func NewHealth(check func(context.Context) error, m *Metrics, log *slog.Logger) *Health {
	return &Health{check: check, m: m, log: log}
}

// Serving makes the hub report that it is ready, from now until Drain, while
// the store answers. The hub calls it once every listener it serves on is
// bound and handed to its server: before that a probe that saw "ready"
// could send a request where nothing listens yet.
func (h *Health) Serving() { h.serving.Store(true) }

// Drain makes the hub report that it is not ready, so that a load balancer
// stops sending it requests before it stops.
func (h *Health) Drain() { h.draining.Store(true) }

// Register adds /healthz, /readyz and /metrics to a mux.
func (h *Health) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if h.draining.Load() {
			http.Error(w, "shutting down", http.StatusServiceUnavailable)
			return
		}
		if !h.serving.Load() {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), storeAnswers)
		defer cancel()
		if err := h.check(ctx); err != nil {
			h.log.ErrorContext(ctx, "not ready", "error", err.Error())
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})
	metrics := h.m.Handler()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		h.measureStore(r.Context())
		metrics.ServeHTTP(w, r)
	})
}

// measureStore asks the store once for a scrape, so that minosd_store_up is
// true also where nothing asks /readyz. A hub that is still starting has no
// store to ask: the gauge stays 0.
func (h *Health) measureStore(ctx context.Context) {
	if !h.serving.Load() {
		return
	}
	bound, cancel := context.WithTimeout(ctx, storeAnswers)
	defer cancel()
	err := h.check(bound)
	switch {
	case err == nil:
		h.m.storeReachable.Set(1)
	case ctx.Err() == nil: // a scraper that went away says nothing of the store
		h.m.storeReachable.Set(0)
	}
}
