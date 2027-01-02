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
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeChefServer is a minimal in-memory Chef Server: clients, nodes and one policy.
type fakeChefServer struct {
	*httptest.Server
	mu      sync.Mutex
	clients map[string]bool
	nodes   map[string]map[string]interface{}
	posts   atomic.Int64
	// failFirst makes the first N POST /nodes requests return failStatus.
	failFirst  atomic.Int64
	failStatus int
	// failAlways makes every request return failStatus.
	failAlways bool
	// forbidFirst makes the first N POST /clients requests return 403, like a
	// loaded server whose authz lookup timed out. forbidAlways returns 403 for
	// every request, like a key without permission.
	forbidFirst   atomic.Int64
	forbidAlways  bool
	clientPosts   atomic.Int64
	forbiddenSeen atomic.Int64
	policy        map[string]interface{}

	// Per-node key support: create_key makes the fake generate a key pair and
	// return the private key. Requests signed by a user listed in clientKeys
	// are verified with that client's public key (independent verifier in
	// signer_test.go); with requireClientSigs any other user gets 401.
	t                 *testing.T
	clientKeys        map[string]*rsa.PublicKey
	requireClientSigs bool
	seen              map[string]int // "user METHOD path" -> count
	// ACL model: only the identity that created a node may update it, except
	// that admin (any user not in clientKeys) always can. A node's own client
	// gets 403 on PUT unless it created the node itself.
	nodeCreator map[string]string // node name -> creating user
	putStatus   map[string]int    // node name -> last PUT status
}

func newFakeChefServer(t *testing.T) *fakeChefServer {
	t.Helper()
	f := &fakeChefServer{
		t:           t,
		clientKeys:  map[string]*rsa.PublicKey{},
		seen:        map[string]int{},
		nodeCreator: map[string]string{},
		putStatus:   map[string]int{},
		clients:     map[string]bool{},
		nodes:       map[string]map[string]interface{}{},
		failStatus:  http.StatusServiceUnavailable,
		policy: map[string]interface{}{
			"revision_id": "rev123",
			"name":        "base",
			"run_list":    []string{"recipe[apache::default]"},
		},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeChefServer) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")

	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	user := r.Header.Get("X-Ops-Userid")
	f.seen[user+" "+r.Method+" "+strings.TrimPrefix(r.URL.Path, "/organizations/test/")]++
	if pub, ok := f.clientKeys[user]; ok {
		apiV, _ := strconv.Atoi(r.Header.Get("X-Ops-Server-Api-Version"))
		verifyRequest(f.t, pub, r, string(raw), "1.1", apiV)
	} else if f.requireClientSigs {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}

	if f.failAlways {
		w.WriteHeader(f.failStatus)
		return
	}
	if f.forbidAlways {
		f.forbiddenSeen.Add(1)
		w.WriteHeader(http.StatusForbidden)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/organizations/test/")
	switch {
	case r.Method == "POST" && path == "clients":
		f.clientPosts.Add(1)
		if f.forbidFirst.Load() > 0 {
			f.forbidFirst.Add(-1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var body map[string]interface{}
		json.NewDecoder(r.Body).Decode(&body)
		name := body["name"].(string)
		if f.clients[name] {
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.clients[name] = true
		f.posts.Add(1)
		resp := map[string]interface{}{"uri": "x"}
		if body["create_key"] == true {
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			f.clientKeys[name] = &key.PublicKey
			priv := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
			if r.Header.Get("X-Ops-Server-Api-Version") == "0" {
				resp["private_key"] = priv
			} else {
				resp["chef_key"] = map[string]interface{}{"name": "default", "private_key": priv}
			}
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(resp)
	case r.Method == "GET" && strings.HasPrefix(path, "clients/"):
		if !f.clients[strings.TrimPrefix(path, "clients/")] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write([]byte(`{"name":"x"}`))
	case r.Method == "POST" && path == "nodes":
		if f.failFirst.Load() > 0 {
			f.failFirst.Add(-1)
			w.WriteHeader(f.failStatus)
			return
		}
		var body map[string]interface{}
		json.NewDecoder(r.Body).Decode(&body)
		name := body["name"].(string)
		if _, ok := f.nodes[name]; ok {
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.nodes[name] = body
		f.nodeCreator[name] = user
		f.posts.Add(1)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"uri":"x"}`))
	case r.Method == "PUT" && strings.HasPrefix(path, "nodes/"):
		name := strings.TrimPrefix(path, "nodes/")
		status := http.StatusOK
		if _, isClient := f.clientKeys[user]; isClient && f.nodeCreator[name] != user {
			status = http.StatusForbidden
		}
		f.putStatus[name] = status
		w.WriteHeader(status)
		w.Write([]byte(`{}`))
	case r.Method == "GET" && strings.HasPrefix(path, "nodes/"):
		n, ok := f.nodes[strings.TrimPrefix(path, "nodes/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(n)
	case r.Method == "GET" && strings.HasPrefix(path, "policy_groups/"):
		json.NewEncoder(w).Encode(f.policy)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func writeTestKey(t *testing.T, dir string) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	path := filepath.Join(dir, "client.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	require.NoError(t, os.WriteFile(path, pemBytes, 0o600))
	return path
}

func testPrecreateConfig(t *testing.T, srv *fakeChefServer, numNodes int) *Config {
	t.Helper()
	dir := t.TempDir()
	cfg := Default()
	cfg.RunChefClient = true
	cfg.LogFile = filepath.Join(dir, "chef-load.log")
	cfg.ChefServerURL = srv.URL + "/organizations/test/"
	cfg.ClientName = "admin"
	cfg.ClientKey = writeTestKey(t, dir)
	cfg.NumNodes = numNodes
	cfg.NodeNamePrefix = "pc"
	cfg.NodesFile = filepath.Join(dir, "pc-nodes.jsonl")
	cfg.LoadMode = "policyfile"
	cfg.PolicyName = "base"
	cfg.PolicyGroup = "prod"
	cfg.PrecreateRate = 0 // unlimited so the tests are fast
	cfg.PrecreateConcurrency = 8
	cfg.PrecreateVerify = true
	return &cfg
}

func TestPrecreate_CreatesClientsNodesAndManifest(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := testPrecreateConfig(t, srv, 25)

	res, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, 25, res.Created)
	assert.Equal(t, 0, res.Failed)
	assert.Equal(t, 0, res.Skipped)
	assert.Len(t, srv.clients, 25)
	assert.Len(t, srv.nodes, 25)

	node := srv.nodes["pc-7"]
	require.NotNil(t, node)
	assert.Equal(t, "base", node["policy_name"])
	assert.Equal(t, "prod", node["policy_group"])
	automatic := node["automatic"].(map[string]interface{})
	assert.Equal(t, "pc-7", automatic["fqdn"])
	assert.Equal(t, "rev123", automatic["policy_revision"])
	assert.NotEmpty(t, node["normal"].(map[string]interface{})["tags"])

	m, err := ReadManifest(cfg.NodesFile)
	require.NoError(t, err)
	assert.Equal(t, "pc", m.Header.NodeNamePrefix)
	require.Len(t, m.Nodes, 25)
	assert.Equal(t, "pc-0", m.Nodes[0].Name)
	assert.Equal(t, "pc-24", m.Nodes[24].Name)
	assert.True(t, m.Nodes[3].UsesPolicyfile())
	assert.Equal(t, "base", m.Nodes[3].PolicyName)
}

func TestPrecreate_ResumeSkipsExistingNodes(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := testPrecreateConfig(t, srv, 10)

	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	postsAfterFirst := srv.posts.Load()

	cfg.NumNodes = 15
	res, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, 5, res.Created)
	assert.Equal(t, 10, res.Existed)
	assert.Equal(t, postsAfterFirst+10, srv.posts.Load(), "only the 5 new nodes should be created (client + node each)")

	m, err := ReadManifest(cfg.NodesFile)
	require.NoError(t, err)
	assert.Len(t, m.Nodes, 15)
}

func TestPrecreate_VerifyRepairsNodeMissingFromServer(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := testPrecreateConfig(t, srv, 5)
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)

	// Someone deleted a node and a client on the server.
	delete(srv.nodes, "pc-2")
	delete(srv.clients, "pc-3")

	res, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, 2, res.Created)
	assert.Equal(t, 3, res.Existed)
	assert.Contains(t, srv.nodes, "pc-2")
	assert.Contains(t, srv.clients, "pc-3")
	m, err := ReadManifest(cfg.NodesFile)
	require.NoError(t, err)
	assert.Len(t, m.Nodes, 5, "manifest must not get duplicate entries")
}

func TestPrecreate_ConflictCountsAsSuccess(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := testPrecreateConfig(t, srv, 4)
	cfg.PrecreateVerify = false
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)

	require.NoError(t, os.Remove(cfg.NodesFile))
	res, err := Precreate(context.Background(), cfg) // everything already exists: 409s
	require.NoError(t, err)
	assert.Equal(t, 0, res.Failed)
	assert.Equal(t, 4, res.Existed)
	m, err := ReadManifest(cfg.NodesFile)
	require.NoError(t, err)
	assert.Len(t, m.Nodes, 4)
}

func TestPrecreate_RetriesTransientServerErrors(t *testing.T) {
	srv := newFakeChefServer(t)
	srv.failFirst.Store(3)
	cfg := testPrecreateConfig(t, srv, 6)
	cfg.PrecreateConcurrency = 1

	withFastRetries(t)
	res, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, 6, res.Created)
	assert.Equal(t, 0, res.Failed)
	assert.Len(t, srv.nodes, 6)
}

func TestPrecreate_AbortsAfterConsecutiveFailures(t *testing.T) {
	srv := newFakeChefServer(t)
	srv.failAlways = true
	cfg := testPrecreateConfig(t, srv, 1000)

	withFastRetries(t)
	res, err := Precreate(context.Background(), cfg)
	require.ErrorIs(t, err, ErrTooManyFailures)
	assert.Greater(t, res.Failed, 0)
	assert.Greater(t, res.Skipped, 0, "run must stop long before all nodes are attempted")
}

func TestPrecreate_CancelStopsCleanlyAndResumes(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := testPrecreateConfig(t, srv, 50)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := Precreate(ctx, cfg)
	require.Error(t, err)
	assert.Equal(t, 0, res.Created)

	// The file is valid and a later run completes the job.
	res, err = Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, 50, res.Created)
}

func TestPrecreate_RejectsManifestForOtherPrefixOrServer(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := testPrecreateConfig(t, srv, 3)
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)

	other := *cfg
	other.NodeNamePrefix = "different"
	_, err = Precreate(context.Background(), &other)
	assert.ErrorContains(t, err, "node_name_prefix")

	other = *cfg
	other.ChefServerURL = "https://other.example.com/organizations/test/"
	_, err = Precreate(context.Background(), &other)
	assert.ErrorContains(t, err, "chef_server_url")
}

func TestPrecreate_LegacyModeUsesRunListAndEnvironment(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := testPrecreateConfig(t, srv, 3)
	cfg.LoadMode = "legacy"
	cfg.ChefEnvironment = "staging"
	cfg.RunLists = [][]string{{"recipe[a]"}, {"role[b]", "recipe[c]"}}

	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)

	node := srv.nodes["pc-1"]
	assert.Equal(t, "staging", node["chef_environment"])
	assert.NotEmpty(t, node["run_list"])
	assert.Nil(t, node["policy_name"])

	m, err := ReadManifest(cfg.NodesFile)
	require.NoError(t, err)
	assert.Equal(t, NodeModeLegacy, m.Nodes[0].Mode)
	assert.Equal(t, "staging", m.Nodes[0].Environment)
	assert.NotEmpty(t, m.Nodes[0].RunList)
}

func TestValidatePrecreateConfig(t *testing.T) {
	good := func() *Config {
		c := Default()
		c.RunChefClient = true
		c.ChefServerURL = "https://x/organizations/o/"
		c.ClientName, c.ClientKey = "a", "k"
		c.NodesFile = "f"
		c.NumNodes = 1
		c.LoadMode = "legacy"
		return &c
	}
	require.NoError(t, validatePrecreateConfig(good()))

	cases := map[string]func(*Config){
		"chef_server_url":   func(c *Config) { c.ChefServerURL = "" },
		"client_name":       func(c *Config) { c.ClientName = "" },
		"num_nodes":         func(c *Config) { c.NumNodes = 0 },
		"nodes_file":        func(c *Config) { c.NodesFile = "" },
		"rate":              func(c *Config) { c.PrecreateRate = -1 },
		"concurrency":       func(c *Config) { c.PrecreateConcurrency = 0 },
		"policy_group":      func(c *Config) { c.LoadMode = "policyfile" },
		"load_mode must be": func(c *Config) { c.LoadMode = "bogus" },
	}
	for want, mutate := range cases {
		c := good()
		mutate(c)
		assert.ErrorContains(t, validatePrecreateConfig(c), want, want)
	}
}

func TestDefault_PrecreateSettings(t *testing.T) {
	cfg := Default()
	assert.Equal(t, 100.0, cfg.PrecreateRate)
	assert.Equal(t, 50, cfg.PrecreateConcurrency)
	assert.True(t, cfg.PrecreateVerify)
	assert.Empty(t, cfg.NodesFile)
}

func TestPrecreate_RetriesTransientForbidden(t *testing.T) {
	srv := newFakeChefServer(t)
	srv.forbidFirst.Store(2) // fewer than maxForbiddenAttempts
	cfg := testPrecreateConfig(t, srv, 4)
	cfg.PrecreateConcurrency = 1

	withFastRetries(t)
	res, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, 4, res.Created)
	assert.Equal(t, 0, res.Failed, "a transient 403 must be retried, not fail the node")
	assert.Len(t, srv.nodes, 4)
}

func TestPrecreate_PersistentForbiddenFailsFast(t *testing.T) {
	srv := newFakeChefServer(t)
	srv.forbidAlways = true
	cfg := testPrecreateConfig(t, srv, 3)
	cfg.PrecreateVerify = false
	cfg.PrecreateConcurrency = 1

	withFastRetries(t)
	res, err := Precreate(context.Background(), cfg)
	// Below maxConsecutiveFailures the run completes; the failed nodes are
	// reported in the result and the command exits non-zero.
	require.NoError(t, err)
	assert.Equal(t, 3, res.Failed)
	assert.Equal(t, 0, res.Created)
	assert.Equal(t, int64(3*maxForbiddenAttempts), srv.forbiddenSeen.Load(), "a persistent 403 is tried exactly maxForbiddenAttempts times per node")
}
