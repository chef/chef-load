//
// Copyright:: Copyright 2026 Progress Software Corporation, Inc.
// License:: Apache License, Version 2.0
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//

package chef_load

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-chef/chef"
	log "github.com/sirupsen/logrus"
)

// Request phases, logged in the "phase" field of every API Request line.
const (
	// phaseEnroll marks the requests that create a node's client and node
	// objects (first run of a new node, and `chef-load precreate`).
	phaseEnroll = "enroll"
	// phaseRun marks every other request.
	phaseRun = "run"
)

// Values of the "outcome" field of the Run ended line.
const (
	outcomeSuccess = "success"
	outcomeFailure = "failure"
	outcomeAborted = "aborted"
)

// RunEndedMsg is the "msg" of the per-run summary line written to the request
// log (log_file) when a simulated chef-client run returns.
const RunEndedMsg = "Run ended"

// maxBodyExcerpt is the longest response body excerpt logged for a non-2xx
// response.
const maxBodyExcerpt = 200

// Error classes of the "error_class" field of the API Request line.
const (
	errClassTimeout = "timeout"
	errClassRefused = "refused"
	errClassTLS     = "tls"
	errClassReset   = "reset"
	errClassDNS     = "dns"
	errClassOther   = "other"
)

// classifyError buckets a request error so a reader can tell a refused
// connection from a timeout without parsing messages. It returns "" for nil.
func classifyError(err error) string {
	if err == nil {
		return ""
	}
	var (
		dnsErr     *net.DNSError
		unknownCA  x509.UnknownAuthorityError
		hostErr    x509.HostnameError
		certInvErr x509.CertificateInvalidError
		recHdrErr  tls.RecordHeaderError
		certVerErr *tls.CertificateVerificationError
		netErr     net.Error
	)
	switch {
	case errors.As(err, &dnsErr):
		return errClassDNS
	case errors.As(err, &unknownCA), errors.As(err, &hostErr), errors.As(err, &certInvErr),
		errors.As(err, &recHdrErr), errors.As(err, &certVerErr):
		return errClassTLS
	case errors.Is(err, syscall.ECONNREFUSED):
		return errClassRefused
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, io.EOF),
		errors.Is(err, io.ErrUnexpectedEOF):
		return errClassReset
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return errClassTimeout
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "tls:") || strings.Contains(msg, "x509:"):
		return errClassTLS
	case strings.Contains(msg, "connection refused"):
		return errClassRefused
	case strings.Contains(msg, "connection reset") || strings.Contains(msg, "broken pipe"):
		return errClassReset
	case strings.Contains(msg, "no such host"):
		return errClassDNS
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded"):
		return errClassTimeout
	}
	return errClassOther
}

// excerpt returns at most maxBodyExcerpt characters of b, whitespace collapsed.
func excerpt(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if r := []rune(s); len(r) > maxBodyExcerpt {
		return string(r[:maxBodyExcerpt])
	}
	return s
}

// readExcerpt reads the start of a response body for the excerpt.
func readExcerpt(body io.Reader) string {
	if body == nil {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(body, 4*maxBodyExcerpt))
	return excerpt(b)
}

// errorBodyExcerpt returns the Chef Server error text go-chef already read
// for a non-2xx response, if err carries one.
func errorBodyExcerpt(err error) string {
	var er *chef.ErrorResponse
	if errors.As(err, &er) && er != nil {
		if len(er.ErrorText) > 0 {
			return excerpt(er.ErrorText)
		}
		return excerpt([]byte(er.ErrorMsg))
	}
	return ""
}

// requestRecord is everything one "API Request" log line reports.
type requestRecord struct {
	NodeName      string
	Method        string
	URL           string
	StatusCode    int
	Duration      time.Duration
	Phase         string
	RequestBytes  int64
	ResponseBytes int64 // -1 when the server did not announce a length
	Err           error
	// NoResponse is true when no HTTP response was received (transport
	// error). Only then is error_class set: for a non-2xx response the
	// status_code already says what happened.
	NoResponse  bool
	BodyExcerpt string // only logged for non-2xx responses
	Headers     http.Header
	// DataCollector marks a request to the data collector (not the Chef
	// Server). It is not logged; it decides which run counter is used.
	DataCollector bool
}

// fields renders the record. The URL loses its query string and fragment
// (presigned links are credentials), and so does any URL in the error text;
// query_redacted is true when a query string was removed. The existing keys (node_name, method, url,
// status_code, request_time_seconds) are unchanged: readers such as
// chef-support parse them by name.
func (r requestRecord) fields() log.Fields {
	url, queryRedacted := redactURL(r.URL)
	f := log.Fields{
		"node_name":            r.NodeName,
		"method":               r.Method,
		"url":                  url,
		"status_code":          r.StatusCode,
		"request_time_seconds": r.Duration.Seconds(),
		"phase":                r.Phase,
		"request_bytes":        r.RequestBytes,
		"response_bytes":       r.ResponseBytes,
	}
	if queryRedacted {
		f["query_redacted"] = true
	}
	if r.Headers != nil {
		f["headers"] = redactHeaders(r.Headers)
	}
	if r.Err != nil {
		f["error"] = redactURLsInText(r.Err.Error())
		if r.NoResponse {
			f["error_class"] = classifyError(r.Err)
		}
	}
	if (r.StatusCode < 200 || r.StatusCode > 299) && r.BodyExcerpt != "" {
		f["response_body_excerpt"] = redactURLsInText(excerpt([]byte(r.BodyExcerpt)))
	}
	return f
}

// logAPIRequest writes the API Request line and counts the request for the
// run it belongs to.
func logAPIRequest(r requestRecord) {
	if r.Phase == "" {
		r.Phase = phaseRun
	}
	recordRunRequest(r.NodeName, r.Phase, r.Method, r.URL, r.StatusCode, r.DataCollector)
	logger.WithFields(r.fields()).Info("API Request")
}

// redactedValue replaces secrets in logged headers.
const redactedValue = "REDACTED"

// redactHeaders returns a copy of h that is safe to write to log_file: the
// data collector token and any Authorization header lose their value.
func redactHeaders(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	for k, v := range h {
		switch strings.ToLower(k) {
		case "x-data-collector-token", "authorization":
			out[k] = []string{redactedValue}
		default:
			out[k] = append([]string(nil), v...)
		}
	}
	return out
}

// --- per-run counters -------------------------------------------------------

// runCounter counts the requests of one simulated chef-client run.
type runCounter struct {
	requests    atomic.Int64
	apiNon2xx   atomic.Int64 // Chef Server requests
	dcNon2xx    atomic.Int64 // data collector requests
	expected404 atomic.Int64 // GET of a node that is about to be created
}

// runCounters maps a node name to the counter of its run in progress. A node
// has one run at a time, so the node name identifies the run.
var runCounters sync.Map

func startRunCounter(nodeName string) *runCounter {
	c := &runCounter{}
	runCounters.Store(nodeName, c)
	return c
}

func endRunCounter(nodeName string) { runCounters.Delete(nodeName) }

// recordRunRequest adds a request to the run of nodeName, if one is in
// progress. Data collector actions are named "<node>::<task>" in the log
// ("nodeName::update") and count towards that node's run. A request is a data
// collector request when the caller says so (dataCollector), when its node
// name has the "::" suffix, or when its URL path ends in "/data-collector"
// (the run-level calls use the plain node name).
func recordRunRequest(nodeName, phase, method, url string, status int, dataCollector bool) {
	isDataCollector := dataCollector || isDataCollectorURL(url)
	if i := strings.Index(nodeName, "::"); i >= 0 {
		nodeName = nodeName[:i]
		isDataCollector = true
	}
	v, ok := runCounters.Load(nodeName)
	if !ok {
		return
	}
	c := v.(*runCounter)
	c.requests.Add(1)
	if status >= 200 && status <= 299 {
		return
	}
	if isDataCollector {
		c.dcNon2xx.Add(1)
		return
	}
	c.apiNon2xx.Add(1)
	if phase == phaseEnroll && method == http.MethodGet && status == http.StatusNotFound &&
		strings.HasSuffix(url, "nodes/"+nodeName) {
		c.expected404.Add(1)
	}
}

// isDataCollectorURL reports whether the URL path ends in /data-collector.
func isDataCollectorURL(rawURL string) bool {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return false
	}
	return strings.HasSuffix(strings.TrimSuffix(u.Path, "/"), "/data-collector")
}

// outcome of a run: aborted when it returned before sending any request,
// failure when a request failed (a 404 for a node that does not exist yet is
// expected and does not count), success otherwise.
func (c *runCounter) outcome(aborted bool) string {
	switch {
	case aborted:
		return outcomeAborted
	case c.apiNon2xx.Load()-c.expected404.Load() > 0: // data collector failures do not count
		return outcomeFailure
	}
	return outcomeSuccess
}

// runEndedFields renders the Run ended line.
func runEndedFields(nodeName, runUUID string, firstRun bool, duration time.Duration, c *runCounter, aborted bool) log.Fields {
	f := log.Fields{
		"node_name":              nodeName,
		"first_run":              firstRun,
		"duration_seconds":       duration.Seconds(),
		"requests":               c.requests.Load(),
		"non_2xx":                c.apiNon2xx.Load() + c.dcNon2xx.Load(),
		"api_non_2xx":            c.apiNon2xx.Load(),
		"data_collector_non_2xx": c.dcNon2xx.Load(),
		"outcome":                c.outcome(aborted),
	}
	if runUUID != "" {
		f["run_uuid"] = runUUID
	}
	for k, v := range identityFields() {
		f[k] = v
	}
	return f
}

// identityLabel is the value of the "identity" log field: the X-Ops-UserId the
// requests are signed with (the node name with per_node_keys, else client_name).
func identityLabel(config *Config, nodeName string) string {
	if config.PerNodeKeys {
		return nodeName
	}
	return config.ClientName
}

// addIdentityFields adds the request identity to a Run ended line.
func addIdentityFields(f log.Fields, config *Config, nodeName string) {
	f["identity"] = identityLabel(config, nodeName)
	f["per_node_keys"] = config.PerNodeKeys
}

// --- identity ---------------------------------------------------------------

var (
	hostnameOnce sync.Once
	hostnameVal  string
)

// identityFields identifies the chef-load process in the lines written once
// per period or per run (not in every request line).
func identityFields() log.Fields {
	hostnameOnce.Do(func() {
		hostnameVal, _ = os.Hostname()
	})
	return log.Fields{"host": hostnameVal, "version": EffectiveVersion()}
}

// --- http clients -----------------------------------------------------------

// defaultRequestTimeoutSeconds is the default of request_timeout_seconds.
const defaultRequestTimeoutSeconds = 60

// dataCollectorConfig is the data collector client configuration for config.
// Timeout is in seconds (see NewDataCollectorClient); 0 disables it.
func dataCollectorConfig(config *Config) *DataCollectorConfig {
	return &DataCollectorConfig{
		Token:   config.DataCollectorToken,
		URL:     config.DataCollectorURL,
		SkipSSL: true,
		Timeout: time.Duration(max(config.RequestTimeoutSeconds, 0)),
	}
}
