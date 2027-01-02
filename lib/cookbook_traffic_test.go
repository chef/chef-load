//
// Copyright:: Copyright 2017-2026 Chef Software, Inc.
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
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cookbookServer is a minimal Chef Server that serves cookbook manifests for
// both the legacy (POST environments/_default/cookbook_versions) and the
// policyfile (GET cookbook_artifacts/...) flows and counts file downloads.
type cookbookServer struct {
	*httptest.Server
	mu         sync.Mutex
	cookbooks  []string       // cookbook names
	files      int            // files per cookbook
	version    string         // legacy cookbook version / policy identifier
	fileGets   map[string]int // node -> file GETs
	manifests  map[string]int // node -> manifest requests (POST cookbook_versions or GET cookbook_artifacts)
	fileDelay  time.Duration
	inFlight   atomic.Int64
	maxFlight  atomic.Int64
	failFiles  atomic.Bool
	dcRequests atomic.Int64
}

func newCookbookServer(t *testing.T, cookbooks []string, files int) *cookbookServer {
	t.Helper()
	s := &cookbookServer{cookbooks: cookbooks, files: files, version: "1.0.0", fileGets: map[string]int{}, manifests: map[string]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.Close)
	return s
}

func (s *cookbookServer) manifest(name string) map[string]interface{} {
	all := make([]map[string]string, 0, s.files)
	for i := 0; i < s.files; i++ {
		all = append(all, map[string]string{
			"name": fmt.Sprintf("recipes/f%d.rb", i), "path": fmt.Sprintf("recipes/f%d.rb", i),
			"checksum": fmt.Sprintf("c%d-%s", i, s.version),
			"url":      fmt.Sprintf("%s/bookshelf/%s/%s/f%d", s.URL, name, s.version, i),
		})
	}
	return map[string]interface{}{"cookbook_name": name, "name": name + "-" + s.version, "version": s.version, "all_files": all}
}

func (s *cookbookServer) handle(w http.ResponseWriter, r *http.Request) {
	user := r.Header.Get("X-Ops-Userid")
	path := strings.TrimPrefix(r.URL.Path, "/organizations/test/")
	w.Header().Set("Content-Type", "application/json")
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.HasPrefix(r.URL.Path, "/bookshelf/"):
		s.fileGets[user]++
		n := s.inFlight.Add(1)
		for {
			m := s.maxFlight.Load()
			if n <= m || s.maxFlight.CompareAndSwap(m, n) {
				break
			}
		}
		s.mu.Unlock()
		time.Sleep(s.fileDelay)
		s.mu.Lock()
		s.inFlight.Add(-1)
		if s.failFiles.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, "body")
	case strings.HasPrefix(path, "nodes/") && r.Method == "GET":
		_, _ = io.WriteString(w, `{"name":"`+strings.TrimPrefix(path, "nodes/")+`"}`)
	case strings.HasPrefix(path, "policy_groups/"):
		locks := map[string]interface{}{}
		for _, c := range s.cookbooks {
			locks[c] = map[string]string{"identifier": s.version, "version": s.version}
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"revision_id": "rev", "name": "base", "run_list": []string{"recipe[" + s.cookbooks[0] + "::default]"}, "cookbook_locks": locks})
	case strings.HasPrefix(path, "cookbook_artifacts/"):
		s.manifests[user]++
		_ = json.NewEncoder(w).Encode(s.manifest(strings.Split(path, "/")[1]))
	case strings.HasSuffix(path, "/cookbook_versions"):
		s.manifests[user]++
		out := map[string]interface{}{}
		for _, c := range s.cookbooks {
			out[c] = s.manifest(c)
		}
		_ = json.NewEncoder(w).Encode(out)
	case path == "data-collector" && r.URL.Path == "/data-collector":
		s.dcRequests.Add(1)
		_, _ = io.WriteString(w, `{}`)
	default:
		_, _ = io.WriteString(w, `{}`)
	}
}

func (s *cookbookServer) gets() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fileGets["admin"]
}

func (s *cookbookServer) setVersion(v string) {
	s.mu.Lock()
	s.version = v
	s.mu.Unlock()
}

func cookbookConfig(t *testing.T, s *cookbookServer, mode string) *Config {
	t.Helper()
	dir := t.TempDir()
	cfg := Default()
	cfg.RunChefClient = true
	cfg.LogFile = filepath.Join(dir, "chef-load.log")
	cfg.ChefServerURL = s.URL + "/organizations/test/"
	cfg.ClientName = "admin"
	cfg.ClientKey = writeTestKey(t, dir)
	cfg.NumNodes = 2
	cfg.LoadMode = "legacy"
	cfg.RunList = []string{"recipe[" + s.cookbooks[0] + "]"}
	cfg.DownloadCookbooks = mode
	cfg.SkipClientCreation = true
	oldOut := logger.Out
	logger.Out = io.Discard
	t.Cleanup(func() { logger.Out = oldOut })
	return &cfg
}

// runOnce runs one simulated chef-client run and waits for it.
func runOnce(t *testing.T, cfg *Config, n runner, requests chan *request) {
	t.Helper()
	done := make(chan int, 1)
	ChefClientRun(cfg, n, requests, done, 0)
	<-done
}

// drain consumes the request channel like Start's aggregator does.
func drain(t *testing.T) (chan *request, func() amountOfRequests) {
	t.Helper()
	requests := make(chan *request)
	agg := amountOfRequests{}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case r := <-requests:
				agg.addRequest(*r)
			case <-stop:
				return
			}
		}
	}()
	return requests, func() amountOfRequests { close(stop); <-stopped; return agg }
}

func policySpec() *NodeSpec {
	return &NodeSpec{Name: "pc-0", PolicyName: "base", PolicyGroup: "prod"}
}

// Bug: with a nodes file runner.FirstRun is never true, so "first" never downloaded.
func TestCookbookDownload_FirstWithNodesFile(t *testing.T) {
	s := newCookbookServer(t, []string{"apache"}, 3)
	cfg := cookbookConfig(t, s, "first")
	cfg.LoadMode = "policyfile"
	requests, _ := drain(t)
	runOnce(t, cfg, runner{NodeName: "pc-0", Spec: policySpec()}, requests)
	assert.Equal(t, 3, s.gets(), "a node from a nodes file must download on its first run")
}

// Bug: policyfile mode ignored download_cookbooks=always.
func TestCookbookDownload_AlwaysPolicyfile(t *testing.T) {
	s := newCookbookServer(t, []string{"apache"}, 3)
	cfg := cookbookConfig(t, s, "always")
	cfg.LoadMode = "policyfile"
	cfg.PolicyName, cfg.PolicyGroup = "base", "prod"
	requests, _ := drain(t)
	n := runner{NodeName: "pc-0", FirstRun: false}
	runOnce(t, cfg, n, requests)
	runOnce(t, cfg, n, requests)
	assert.Equal(t, 6, s.gets())
}

func TestCookbookCache_ColdWarmNewVersion(t *testing.T) {
	for _, mode := range []string{"legacy", "policyfile"} {
		t.Run(mode, func(t *testing.T) {
			s := newCookbookServer(t, []string{"apache", "nginx"}, 3)
			cfg := cookbookConfig(t, s, "first")
			n := runner{NodeName: "pc-0", Cookbooks: newCookbookCache(cfg)}
			if mode == "policyfile" {
				cfg.LoadMode = "policyfile"
				n.Spec = policySpec() // nodes-file node: FirstRun stays false
			}
			requests, _ := drain(t)

			runOnce(t, cfg, n, requests)
			assert.Equal(t, 6, s.gets(), "cold run downloads every file")
			runOnce(t, cfg, n, requests)
			runOnce(t, cfg, n, requests)
			assert.Equal(t, 6, s.gets(), "warm runs download nothing")
			assert.Equal(t, 3, s.manifests["admin"], "but still resolve the cookbooks")

			s.setVersion("2.0.0")
			runOnce(t, cfg, n, requests)
			assert.Equal(t, 12, s.gets(), "a new cookbook version downloads again")
			runOnce(t, cfg, n, requests)
			assert.Equal(t, 12, s.gets())
			assert.Len(t, n.Cookbooks.synced, 2, "the new version replaces the old entry")

			// A second node has its own cold cache; a replaced node starts cold.
			runOnce(t, cfg, runner{NodeName: "pc-1", Spec: n.Spec, Cookbooks: newCookbookCache(cfg)}, requests)
			assert.Equal(t, 18, s.gets())
		})
	}
}

func TestCookbookDownload_AlwaysAndNever(t *testing.T) {
	for _, mode := range []string{"legacy", "policyfile"} {
		s := newCookbookServer(t, []string{"apache"}, 4)
		cfg := cookbookConfig(t, s, "always")
		n := runner{NodeName: "pc-0", Cookbooks: newCookbookCache(cfg)}
		assert.Nil(t, n.Cookbooks, "always keeps no node state")
		if mode == "policyfile" {
			cfg.LoadMode, n.Spec = "policyfile", policySpec()
		}
		requests, _ := drain(t)
		runOnce(t, cfg, n, requests)
		runOnce(t, cfg, n, requests)
		assert.Equal(t, 8, s.gets(), mode+": always downloads every run")

		cfg.DownloadCookbooks = "never"
		runOnce(t, cfg, n, requests)
		assert.Equal(t, 8, s.gets(), mode+": never downloads nothing")
	}
}

func TestCookbookCache_FailedDownloadIsRetried(t *testing.T) {
	s := newCookbookServer(t, []string{"apache"}, 2)
	cfg := cookbookConfig(t, s, "first")
	n := runner{NodeName: "pc-0", Cookbooks: newCookbookCache(cfg)}
	requests, _ := drain(t)
	s.failFiles.Store(true)
	runOnce(t, cfg, n, requests)
	assert.Empty(t, n.Cookbooks.synced, "a failed sync is not remembered")
	s.failFiles.Store(false)
	runOnce(t, cfg, n, requests)
	assert.Equal(t, 4, s.gets())
	assert.Len(t, n.Cookbooks.synced, 1)
}

func TestCookbookCache_OnlyForFirst(t *testing.T) {
	cfg := Default()
	assert.Nil(t, newCookbookCache(&cfg))
	cfg.DownloadCookbooks = "first"
	assert.NotNil(t, newCookbookCache(&cfg))
}

func TestCookbookCache_BytesPerNode(t *testing.T) {
	const nodes, ckbks = 50000, 10
	caches := make([]*cookbookCache, nodes)
	var before, after runtimeMem
	before.read()
	for i := range caches {
		c := &cookbookCache{}
		for j := 0; j < ckbks; j++ {
			c.add(stampFor(fmt.Sprintf("cookbook-%d", j), "1.0.0"))
		}
		caches[i] = c
	}
	after.read()
	perNode := float64(after.heap-before.heap) / nodes
	t.Logf("cookbook cache: %.0f bytes/node for %d cookbooks (%d nodes)", perNode, ckbks, nodes)
	assert.Less(t, perNode, 512.0)
	assert.Len(t, caches[0].synced, ckbks)
}

func runMaxFlight(t *testing.T, runs, threads, maxConc int) int64 {
	t.Helper()
	s := newCookbookServer(t, []string{"apache"}, 24)
	s.fileDelay = 10 * time.Millisecond
	cfg := cookbookConfig(t, s, "always")
	cfg.DownloadThreads, cfg.MaxConcurrentDownloads = threads, maxConc
	requests, stop := drain(t)
	var wg sync.WaitGroup
	for i := 0; i < runs; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runOnce(t, cfg, runner{NodeName: "pc-0"}, requests)
		}()
	}
	wg.Wait()
	agg := stop()
	total := uint64(0)
	for r, c := range agg {
		if strings.Contains(r.Url, "/bookshelf/") {
			total += c
		}
	}
	assert.Equal(t, uint64(runs*24), total, "every file requested exactly once per run")
	return s.maxFlight.Load()
}

func TestDownloadThreads_BoundsConcurrency(t *testing.T) {
	assert.EqualValues(t, 1, runMaxFlight(t, 1, 1, 0), "download_threads = 1 is sequential")
	got := runMaxFlight(t, 1, 5, 0)
	assert.EqualValues(t, 5, got, "one run uses exactly download_threads connections")
	assert.LessOrEqual(t, runMaxFlight(t, 4, 5, 0), int64(4*5))
}

func TestMaxConcurrentDownloads_GlobalCap(t *testing.T) {
	got := runMaxFlight(t, 4, 10, 3)
	assert.LessOrEqual(t, got, int64(3), "never more than max_concurrent_downloads in flight")
	assert.Greater(t, got, int64(1))
}

func TestDataCollectorClient_SharedAcrossRuns(t *testing.T) {
	s := newCookbookServer(t, []string{"apache"}, 1)
	var conns atomic.Int64
	dc := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, `{}`)
	}))
	dc.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			conns.Add(1)
		}
	}
	dc.Start()
	t.Cleanup(dc.Close)

	cfg := cookbookConfig(t, s, "never")
	cfg.DataCollectorURL = dc.URL + "/data-collector/v0/"
	requests, stop := drain(t)
	const runs = 20
	for i := 0; i < runs; i++ {
		runOnce(t, cfg, runner{NodeName: "pc-0"}, requests)
	}
	first, err := getDataCollectorClient(cfg, requests)
	require.NoError(t, err)
	second, _ := getDataCollectorClient(cfg, requests)
	assert.Same(t, first, second)
	assert.Same(t, first.Client.Transport, second.Client.Transport)
	dataCollectorClientsMu.Lock()
	n := 0
	for k := range dataCollectorClients {
		if k.url == cfg.DataCollectorURL {
			n++
		}
	}
	dataCollectorClientsMu.Unlock()
	assert.Equal(t, 1, n, "%d runs must create exactly one client", runs)
	assert.EqualValues(t, 1, conns.Load(), "sequential runs reuse one keep-alive connection")
	agg := stop()
	posts := uint64(0)
	for r, c := range agg {
		if strings.Contains(r.Url, "/data-collector/v0/") {
			posts += c
		}
	}
	assert.Equal(t, uint64(runs*3), posts, "run start, run stop and the node action of every run")
}

func TestDataCollectorClient_BadURL(t *testing.T) {
	cfg := testConfig()
	cfg.DataCollectorURL = "http://bad host/\x7f"
	_, err := getDataCollectorClient(cfg, make(chan *request))
	assert.Error(t, err)
}

func TestRequestProfile_KeepsStatusesDistinct(t *testing.T) {
	agg := amountOfRequests{}
	for _, code := range []int{200, 402, 403, 406, 503, 999} {
		agg.addRequest(request{Method: "POST", Url: "https://x/organizations/o/data-collector", StatusCode: code})
	}
	assert.Len(t, agg, 6, "each status (999 = client-side error/timeout) is its own row")
}

type runtimeMem struct{ heap uint64 }

func (m *runtimeMem) read() {
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	m.heap = ms.HeapAlloc
}
