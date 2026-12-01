package obs

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// seriesOf counts the time series of one metric.
func seriesOf(t *testing.T, m *Metrics, name string) int {
	t.Helper()
	families, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == name {
			return len(f.GetMetric())
		}
	}
	return 0
}

// TestMethodLabelIsFromAFixedSet: the method of a request is whatever token
// the caller sent, before any credential was looked at. It must not become
// a label value, a span name or a log field as it was sent: every distinct
// value would be a time series that lives as long as the process.
func TestMethodLabelIsFromAFixedSet(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	m := NewMetrics("test")
	tracing, err := NewTracing(t.Context(), "", "test")
	if err != nil {
		t.Fatal(err)
	}
	h := Middleware(log, m, tracing, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, "/x", nil))
	}
	known := seriesOf(t, m, "minosd_http_requests_total")
	if known != 7 {
		t.Fatalf("7 methods of HTTP gave %d series", known)
	}
	const marker = "ZZMADEUP"
	for i := range 300 {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(fmt.Sprintf("%s%d", marker, i), "/x", nil))
	}
	if got := seriesOf(t, m, "minosd_http_requests_total"); got != known+1 {
		t.Errorf("300 made-up methods gave %d new series, want 1 (\"other\")", got-known)
	}
	if strings.Contains(logs.String(), marker) {
		t.Error("the log holds a method as the caller sent it")
	}
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if strings.Contains(rec.Body.String(), marker) {
		t.Error("/metrics holds a method as the caller sent it")
	}
	if !strings.Contains(rec.Body.String(), `method="other"`) {
		t.Error("/metrics has no series for the methods it does not know")
	}
}

func TestMethodLabel(t *testing.T) {
	for in, want := range map[string]string{"GET": "GET", "DELETE": "DELETE", "get": "other", "QQ1": "other", "": "other", "CONNECT": "other"} {
		if got := methodLabel(in); got != want {
			t.Errorf("methodLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestStoreTimesAreHistograms: the store's times and the times of the
// link's publication gate reach their histograms, in seconds.
func TestStoreTimesAreHistograms(t *testing.T) {
	m := NewMetrics("v0")
	m.WriterWaited(30 * time.Millisecond)
	m.Committed(2 * time.Millisecond)
	m.Committed(4 * time.Millisecond)
	m.LinkGateWaited(700 * time.Millisecond)
	m.LinkGateHeld(3 * time.Millisecond)
	m.LinkGateHeld(5 * time.Millisecond)
	m.LinkGateHeld(7 * time.Millisecond)
	families, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		count uint64
		sum   float64
	}{
		"minosd_store_writer_wait_duration_seconds": {1, 0.030},
		"minosd_store_commit_duration_seconds":      {2, 0.006},
		"minosd_link_publication_gate_wait_seconds": {1, 0.700},
		"minosd_link_publication_gate_held_seconds": {3, 0.015},
	}
	for _, f := range families {
		w, ok := want[f.GetName()]
		if !ok {
			continue
		}
		delete(want, f.GetName())
		h := f.GetMetric()[0].GetHistogram()
		if h.GetSampleCount() != w.count || h.GetSampleSum() < w.sum*0.999 || h.GetSampleSum() > w.sum*1.001 {
			t.Errorf("%s: count %d, sum %g; want %d, %g", f.GetName(), h.GetSampleCount(), h.GetSampleSum(), w.count, w.sum)
		}
	}
	for name := range want {
		t.Errorf("%s is not registered", name)
	}
}
