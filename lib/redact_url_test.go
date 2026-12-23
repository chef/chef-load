package chef_load

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Fake values only.
const presignedQuery = "X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=AKIAFAKE%2F20260101%2Fus-east-1%2Fs3%2Faws4_request" +
	"&X-Amz-Expires=57600&X-Amz-Signature=deadbeef"

func assertNoQuery(t *testing.T, what, s string) {
	t.Helper()
	assert.NotContains(t, s, "X-Amz", what)
	assert.NotContains(t, s, "deadbeef", what)
	assert.NotContains(t, s, "?", what)
}

func TestRedactURL(t *testing.T) {
	got, red := redactURL("https://bookshelf.example:443/bkt/abc?" + presignedQuery + "#frag")
	assert.Equal(t, "https://bookshelf.example:443/bkt/abc", got)
	assert.True(t, red)
	got, red = redactURL("https://chef.example/organizations/o/nodes/n1")
	assert.Equal(t, "https://chef.example/organizations/o/nodes/n1", got)
	assert.False(t, red)
	assert.Equal(t, `Get "https://h/p": EOF`, redactURLsInText(`Get "https://h/p?X-Amz-Signature=deadbeef": EOF`))
	assert.Equal(t, "plain text? no url", redactURLsInText("plain text? no url"))
}

func TestRequestRecordRedactsQuery(t *testing.T) {
	u := "https://bookshelf.example/bkt/abc?" + presignedQuery
	f := requestRecord{
		NodeName: "n1", Method: "GET", URL: u, StatusCode: 999, NoResponse: true,
		Err: fmt.Errorf("Get %q: EOF", u),
	}.fields()
	assert.Equal(t, "https://bookshelf.example/bkt/abc", f["url"])
	assert.Equal(t, true, f["query_redacted"])
	raw, _ := json.Marshal(f)
	assertNoQuery(t, "record", string(raw))
	assertNoQuery(t, "error", f["error"].(string))

	f = requestRecord{NodeName: "n1", Method: "GET", URL: "https://c.example/nodes/n1", StatusCode: 200}.fields()
	assert.Equal(t, "https://c.example/nodes/n1", f["url"])
	_, has := f["query_redacted"]
	assert.False(t, has)
}

// The server must still receive the query string: only the log copy changes.
func TestPresignedRequestLoggedWithoutQueryServerGetsIt(t *testing.T) {
	lines := captureLog(t)
	var mu sync.Mutex
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotQuery = r.URL.RawQuery
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	client, err := getAPIClient("admin", writeTestKey(t, t.TempDir()), srv.URL+"/organizations/test/", 5)
	require.NoError(t, err)
	reqs := make(chan *request, 10)

	res, err := apiRequest(client, "n1", "18.0.0", "GET", srv.URL+"/bkt/abc?"+presignedQuery, nil, nil, nil, reqs) //nolint:bodyclose
	require.NoError(t, err)
	require.NotNil(t, res)

	mu.Lock()
	assert.Equal(t, presignedQuery, gotQuery, "server must receive the query intact")
	mu.Unlock()
	ls := lines()
	require.Len(t, ls, 1)
	assert.Equal(t, srv.URL+"/bkt/abc", ls[0]["url"])
	assert.Equal(t, true, ls[0]["query_redacted"])
	raw, _ := json.Marshal(ls[0])
	assertNoQuery(t, "line", string(raw))
	assert.Equal(t, srv.URL+"/bkt/abc", (<-reqs).Url)
}

// A transport error is a *url.Error whose text embeds the full URL.
func TestTransportErrorTextRedacted(t *testing.T) {
	lines := captureLog(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, _ := w.(http.Hijacker)
		c, _, _ := hj.Hijack()
		_ = c.Close()
	}))
	defer srv.Close()
	client, err := getAPIClient("admin", writeTestKey(t, t.TempDir()), srv.URL+"/organizations/test/", 5)
	require.NoError(t, err)

	_, err = apiRequest(client, "n1", "18.0.0", "GET", srv.URL+"/bkt/abc?"+presignedQuery, nil, nil, nil, make(chan *request, 10)) //nolint:bodyclose
	require.Error(t, err)
	require.Contains(t, err.Error(), "X-Amz", "precondition: the raw error carries the URL")

	ls := lines()
	require.Len(t, ls, 1)
	assertNoQuery(t, "error", ls[0]["error"].(string))
	assert.Contains(t, ls[0]["error"], srv.URL+"/bkt/abc")
	assert.NotEmpty(t, ls[0]["error_class"])
	assertNoQuery(t, "error_class", ls[0]["error_class"].(string))
}

func TestLogHookScrubsOtherLogLines(t *testing.T) {
	lines := captureLog(t)
	u := "https://bookshelf.example/bkt/abc?" + presignedQuery
	logger.WithFields(log.Fields{"error": errors.New(`Get "` + u + `": EOF`), "other": "see " + u}).
		Warn("failed " + u)
	logger.WithFields(runEndedFields("n1", "uuid", false, 0, &runCounter{}, false)).Info(RunEndedMsg)
	logger.WithFields(loadStatsFields(&loadStats{}, time.Now(), 1, 1)).Info(LoadStatsMsg)
	ls := lines()
	require.Len(t, ls, 3)
	for _, l := range ls {
		raw, _ := json.Marshal(l)
		assertNoQuery(t, "line", string(raw))
	}
	assert.Contains(t, ls[0]["error"], "https://bookshelf.example/bkt/abc")
}

func TestApiRequestCreateErrorLogRedacted(t *testing.T) {
	// A URL that cannot be parsed makes NewRequest fail; the log line must
	// not carry its query.
	var buf strings.Builder
	std := log.StandardLogger()
	oldOut, oldFmt := std.Out, std.Formatter
	log.SetOutput(&buf)
	log.SetFormatter(&log.JSONFormatter{})
	defer func() { log.SetOutput(oldOut); log.SetFormatter(oldFmt) }()
	client, err := getAPIClient("admin", writeTestKey(t, t.TempDir()), "https://c.example/", 5)
	require.NoError(t, err)
	_, err = apiRequest(client, "n1", "18.0.0", "GET", "https://bad host/x?"+presignedQuery, nil, nil, nil, make(chan *request, 1)) //nolint:bodyclose
	require.Error(t, err)
	assertNoQuery(t, "create error line", buf.String())
}
