package chef_load

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
)

// captureLog redirects the request logger to a buffer and returns a function
// that returns the JSON lines written so far.
func captureLog(t *testing.T) func() []map[string]interface{} {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	oldOut, oldFmt := logger.Out, logger.Formatter
	logger.Out = writerFunc(func(b []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(b) })
	logger.Formatter = UTCFormatter{&log.JSONFormatter{TimestampFormat: time.RFC3339Nano}}
	t.Cleanup(func() { logger.Out, logger.Formatter = oldOut, oldFmt })
	return func() []map[string]interface{} {
		mu.Lock()
		defer mu.Unlock()
		var out []map[string]interface{}
		for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			if l == "" {
				continue
			}
			m := map[string]interface{}{}
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Fatalf("bad log line %q: %v", l, err)
			}
			out = append(out, m)
		}
		return out
	}
}

func TestClassifyError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"refused", &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, "refused"},
		{"reset", fmt.Errorf("read: %w", syscall.ECONNRESET), "reset"},
		{"eof", fmt.Errorf("Get x: %w", io.EOF), "reset"},
		{"dns", &net.DNSError{Err: "no such host", Name: "x"}, "dns"},
		{"tls", x509.UnknownAuthorityError{}, "tls"},
		{"tls text", errors.New("remote error: tls: bad certificate"), "tls"},
		{"deadline", context.DeadlineExceeded, "timeout"},
		{"client timeout", errors.New("Client.Timeout exceeded while awaiting headers"), "timeout"},
		{"other", errors.New("boom"), "other"},
	}
	for _, c := range cases {
		if got := classifyError(c.err); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRequestRecordFields(t *testing.T) {
	r := requestRecord{NodeName: "n1", Method: "GET", URL: "https://x/nodes/n1", StatusCode: 200,
		Duration: 1234567 * time.Nanosecond, Phase: phaseRun, RequestBytes: 3, ResponseBytes: 9,
		BodyExcerpt: "ignored for 2xx"}
	f := r.fields()
	for _, k := range []string{"node_name", "method", "url", "status_code", "request_time_seconds"} {
		if _, ok := f[k]; !ok {
			t.Errorf("existing key %s missing", k)
		}
	}
	if f["request_time_seconds"].(float64) != 0.001234567 {
		t.Errorf("latency truncated: %v", f["request_time_seconds"])
	}
	for _, k := range []string{"error", "error_class", "response_body_excerpt", "host", "version"} {
		if _, ok := f[k]; ok {
			t.Errorf("%s must not be set on a successful request", k)
		}
	}

	r.StatusCode, r.Err, r.BodyExcerpt = 404, errors.New("GET x: 404"), strings.Repeat("é", 500)
	f = r.fields()
	if f["error"] != "GET x: 404" || f["status_code"] != 404 {
		t.Errorf("error fields: %v %v", f["error"], f["status_code"])
	}
	if _, ok := f["error_class"]; ok {
		t.Errorf("HTTP response must not set error_class: %v", f["error_class"])
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, "refused"},
		{context.DeadlineExceeded, "timeout"},
	} {
		tr := requestRecord{StatusCode: 999, Err: c.err, NoResponse: true}
		if got := tr.fields()["error_class"]; got != c.want {
			t.Errorf("transport error class %v, want %s", got, c.want)
		}
	}
	if n := len([]rune(f["response_body_excerpt"].(string))); n != maxBodyExcerpt {
		t.Errorf("excerpt length %d", n)
	}
}

func TestRedactHeaders(t *testing.T) {
	h := http.Header{}
	h.Set("X-Data-Collector-Token", "s3cret")
	h.Set("Authorization", "Bearer s3cret")
	h.Set("Content-Type", "application/json")
	out := redactHeaders(h)
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "s3cret") {
		t.Fatalf("secret leaked: %s", b)
	}
	if out["Content-Type"][0] != "application/json" {
		t.Errorf("other headers must be kept: %v", out)
	}
	if h.Get("X-Data-Collector-Token") != "s3cret" {
		t.Error("original header modified")
	}
}

func TestDataCollectorLogRedactsTokenAndUsesNodeName(t *testing.T) {
	lines := captureLog(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "bad payload")
	}))
	defer srv.Close()
	reqs := make(chan *request, 10)
	c, err := NewDataCollectorClient(&DataCollectorConfig{Token: "s3cret", URL: srv.URL, SkipSSL: true, Timeout: 5}, reqs)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Update("n1", map[string]string{"a": "b"}) //nolint:bodyclose // test discards the response
	ls := lines()
	if len(ls) != 1 {
		t.Fatalf("got %d lines", len(ls))
	}
	raw, _ := json.Marshal(ls[0])
	if strings.Contains(string(raw), "s3cret") {
		t.Fatalf("token logged: %s", raw)
	}
	if ls[0]["node_name"] != "n1" || ls[0]["phase"] != "run" || ls[0]["response_body_excerpt"] != "bad payload" {
		t.Errorf("unexpected line: %s", raw)
	}
	if ls[0]["request_bytes"].(float64) <= 0 {
		t.Errorf("request_bytes: %v", ls[0]["request_bytes"])
	}
}

func TestRequestTimeout(t *testing.T) {
	lines := captureLog(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2500 * time.Millisecond)
	}))
	defer srv.Close()
	c, _ := NewDataCollectorClient(&DataCollectorConfig{Token: "t", URL: srv.URL, SkipSSL: true, Timeout: 1}, make(chan *request, 10))
	start := time.Now()
	_, _ = c.Update("n1", map[string]string{}) //nolint:bodyclose // test discards the response
	if time.Since(start) > 2*time.Second {
		t.Fatal("timeout not applied")
	}
	l := lines()[0]
	if l["status_code"].(float64) != 999 || l["error_class"] != "timeout" || l["error"] == nil {
		t.Errorf("unexpected line: %v", l)
	}
}

func TestDataCollectorConfigTimeout(t *testing.T) {
	cfg := Default()
	if cfg.RequestTimeoutSeconds != 60 {
		t.Fatalf("default %d", cfg.RequestTimeoutSeconds)
	}
	if got := dataCollectorConfig(&cfg).Timeout; got != 60 {
		t.Errorf("data collector timeout %d", got)
	}
}

func TestRunCounterAndRunEnded(t *testing.T) {
	c := startRunCounter("node-a")
	defer endRunCounter("node-a")
	recordRunRequest("node-a", phaseEnroll, "GET", "https://s/nodes/node-a", 404, false) // expected
	recordRunRequest("node-a", phaseEnroll, "POST", "https://s/nodes", 201, false)
	recordRunRequest("node-a::update", phaseRun, "POST", "https://dc", 200, false)
	recordRunRequest("other", phaseRun, "GET", "x", 500, false) // other node's run: not counted
	if c.requests.Load() != 3 || c.apiNon2xx.Load() != 1 || c.outcome(false) != "success" {
		t.Fatalf("counts %d %d %s", c.requests.Load(), c.apiNon2xx.Load(), c.outcome(false))
	}
	recordRunRequest("node-a", phaseRun, "PUT", "https://s/nodes/node-a", 500, false)
	if c.outcome(false) != "failure" {
		t.Error("expected failure")
	}
	if c.outcome(true) != "aborted" {
		t.Error("expected aborted")
	}
	f := runEndedFields("node-a", "uuid-1", true, 1500*time.Millisecond, c, false)
	for _, k := range []string{"node_name", "run_uuid", "first_run", "duration_seconds", "requests", "non_2xx", "api_non_2xx", "data_collector_non_2xx", "outcome", "host", "version"} {
		if _, ok := f[k]; !ok {
			t.Errorf("missing %s", k)
		}
	}
	if f["duration_seconds"].(float64) != 1.5 || f["requests"].(int64) != 4 {
		t.Errorf("fields %v", f)
	}
}

func TestRunOutcomeSeparatesAPIAndDataCollector(t *testing.T) {
	const n = "node-dc"
	c := startRunCounter(n)
	defer endRunCounter(n)
	recordRunRequest(n, phaseEnroll, "GET", "https://s/nodes/"+n, 404, false) // expected
	if c.outcome(false) != outcomeSuccess {
		t.Error("expected enroll 404 must be success")
	}
	recordRunRequest(n+"::update", phaseRun, "POST", "https://dc", 500, false)
	if c.outcome(false) != outcomeSuccess {
		t.Error("data collector 500 must not fail the run")
	}
	f := runEndedFields(n, "u", false, time.Second, c, false)
	if f["data_collector_non_2xx"].(int64) != 1 || f["api_non_2xx"].(int64) != 1 || f["non_2xx"].(int64) != 2 || f["outcome"] != outcomeSuccess {
		t.Errorf("fields %v", f)
	}
	recordRunRequest(n, phaseRun, "PUT", "https://s/nodes/"+n, 500, false)
	if c.outcome(false) != outcomeFailure {
		t.Error("API 500 must fail the run")
	}
}

func TestLoadStatsLineHasIdentityAndFinalFlush(t *testing.T) {
	lines := captureLog(t)
	s := newLoadStats(time.Now().Add(-5 * time.Second))
	flushLoadStats(s, time.Now(), 10, 10)
	ls := lines()
	if len(ls) != 1 {
		t.Fatalf("got %d lines", len(ls))
	}
	l := ls[0]
	if l["msg"] != LoadStatsMsg || l["final"] != true || l["host"] == nil || l["version"] != EffectiveVersion() {
		t.Errorf("unexpected line %v", l)
	}
	if l["stats_version"].(float64) != 1 || l["period_seconds"].(float64) <= 0 {
		t.Errorf("chef-support requires stats_version 1 and period_seconds>0: %v", l)
	}
}

func TestLogTimestampHasSubsecondPrecision(t *testing.T) {
	lines := captureLog(t)
	logAPIRequest(requestRecord{NodeName: "n", Method: "GET", URL: "u", StatusCode: 200})
	ts, _ := lines()[0]["time"].(string)
	if _, err := time.Parse(time.RFC3339Nano, ts); err != nil || !strings.Contains(ts, ".") && !strings.HasSuffix(ts, "Z") {
		t.Errorf("time %q", ts)
	}
}

func TestRunOutcomePlainNodeNameDataCollector500(t *testing.T) {
	const n = "node-plain"
	const dc = "https://automate/organizations/org/data-collector"
	for _, flag := range []bool{false, true} { // path rule alone, then field
		c := startRunCounter(n)
		recordRunRequest(n, phaseEnroll, "GET", "https://s/organizations/org/nodes/"+n, 404, false) // expected
		recordRunRequest(n, phaseRun, "POST", "https://s/organizations/org/nodes", 201, false)
		u := dc
		if flag {
			u = "https://automate/other"
		}
		recordRunRequest(n, phaseRun, "POST", u, 500, flag)
		recordRunRequest(n, phaseRun, "POST", u, 500, flag)
		f := runEndedFields(n, "u", false, time.Second, c, false)
		if f["outcome"] != outcomeSuccess || f["data_collector_non_2xx"].(int64) != 2 || f["api_non_2xx"].(int64) != 1 {
			t.Errorf("flag=%v fields %v", flag, f)
		}
		recordRunRequest(n, phaseRun, "PUT", "https://s/organizations/org/nodes/"+n, 500, false)
		if c.outcome(false) != outcomeFailure {
			t.Error("real API 500 must fail the run")
		}
		endRunCounter(n)
	}
}
