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

package commands

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	chef_load "github.com/chef/chef-load/v4/lib"
)

// runCLI runs chef-load (this test binary, see TestMain) with args and returns
// its combined output and exit code.
func runCLI(t *testing.T, args ...string) (string, int) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
	cmd.Env = append(os.Environ(), "CHEF_LOAD_RUN_MAIN=1", "HOME="+t.TempDir())
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("could not run chef-load: %v", err)
	}
	return out.String(), code
}

// fakeServer is a minimal Chef Server: clients and nodes, an environment, and
// the endpoints a simulated chef-client run touches.
type fakeServer struct {
	*httptest.Server
	mu       sync.Mutex
	clients  map[string]bool
	nodes    map[string]bool
	creates  int
	requests map[string]int
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	f := &fakeServer{clients: map[string]bool{}, nodes: map[string]bool{}, requests: map[string]int{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		p := strings.TrimPrefix(r.URL.Path, "/organizations/test/")
		f.requests[r.Method+" "+strings.Split(p, "/")[0]]++
		switch {
		case r.Method == "POST" && (p == "clients" || p == "nodes"):
			var b map[string]interface{}
			json.NewDecoder(r.Body).Decode(&b)
			name, _ := b["name"].(string)
			set := f.clients
			if p == "nodes" {
				set = f.nodes
			}
			if set[name] {
				w.WriteHeader(http.StatusConflict)
				return
			}
			set[name] = true
			f.creates++
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"uri":"x"}`))
		case r.Method == "GET" && strings.HasPrefix(p, "clients/"):
			if !f.clients[strings.TrimPrefix(p, "clients/")] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Write([]byte(`{"name":"x"}`))
		case r.Method == "GET" && strings.HasPrefix(p, "nodes/"):
			name := strings.TrimPrefix(p, "nodes/")
			if !f.nodes[name] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Write([]byte(`{"name":"` + name + `","chef_environment":"_default","run_list":["recipe[a]"]}`))
		case r.Method == "PUT" && strings.HasPrefix(p, "nodes/"):
			w.Write([]byte(`{}`))
		case strings.HasPrefix(p, "environments"):
			w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// cliFixture writes a config file and key and returns the config path.
func cliFixture(t *testing.T, srv *fakeServer, numNodes int, extra string) string {
	t.Helper()
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	keyPath := filepath.Join(dir, "admin.pem")
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600))

	cfg := filepath.Join(dir, "chef-load.toml")
	toml := strings.Join([]string{
		`log_file = "` + filepath.Join(dir, "chef-load.log") + `"`,
		`chef_server_url = "` + srv.URL + `/organizations/test"`,
		`client_name = "admin"`,
		`client_key = "` + keyPath + `"`,
		`node_name_prefix = "cli"`,
		`num_nodes = ` + itoa(numNodes),
		`load_mode = "legacy"`,
		`run_list = ["recipe[a]"]`,
		`interval = 1`,
		extra,
	}, "\n")
	require.NoError(t, os.WriteFile(cfg, []byte(toml), 0o600))
	return cfg
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestCLI_Version(t *testing.T) {
	out, code := runCLI(t, "version")
	assert.Equal(t, 0, code)
	assert.Equal(t, "chef-load "+chef_load.EffectiveVersion(), strings.TrimSpace(out))
}

func TestCLI_InitPrintsSampleConfig(t *testing.T) {
	out, code := runCLI(t, "init")
	assert.Equal(t, 0, code)
	for _, key := range []string{"nodes_file", "precreate_rate", "precreate_concurrency", "precreate_verify", "use_precreated_nodes", "load_mode"} {
		assert.Contains(t, out, key, "sample config documents %s", key)
	}
}

func TestCLI_UnknownSubcommandIsSilentlyIgnored(t *testing.T) {
	// Existing behavior (also in 4.0.0): the root command has a no-op Run, so an
	// unknown word does nothing and exits 0. This pins it so a change is deliberate.
	out, code := runCLI(t, "bogus")
	assert.Equal(t, 0, code)
	assert.Empty(t, strings.TrimSpace(out))
}

func TestCLI_MissingConfigFileFails(t *testing.T) {
	out, code := runCLI(t, "precreate", "--config", filepath.Join(t.TempDir(), "nope.toml"))
	assert.Equal(t, 1, code)
	assert.Contains(t, out, "Unable read config")
}

func TestCLI_PrecreateWithoutServerFails(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "c.toml")
	require.NoError(t, os.WriteFile(cfg, []byte(`num_nodes = 1`+"\n"), 0o600))
	out, code := runCLI(t, "precreate", "--config", cfg)
	assert.Equal(t, 1, code)
	assert.Contains(t, out, "chef_server_url or data_collector_url")
}

func TestCLI_PrecreateThenStartUsesExistingNodes(t *testing.T) {
	if !stopSignalSupported {
		t.Skip("stopping chef-load start with a signal is not supported on Windows")
	}
	srv := newFakeServer(t)
	cfg := cliFixture(t, srv, 12, "")

	// precreate: creates clients and nodes, writes the nodes file next to the config.
	out, code := runCLI(t, "precreate", "--config", cfg, "--rate", "0", "--concurrency", "4")
	require.Equal(t, 0, code, out)
	assert.Contains(t, out, "Pre-create finished")
	assert.Len(t, srv.clients, 12)
	assert.Len(t, srv.nodes, 12)

	nodesFile := filepath.Join(filepath.Dir(cfg), "cli-nodes.jsonl")
	m, err := chef_load.ReadManifest(nodesFile)
	require.NoError(t, err, "the nodes file defaults to the config file's directory")
	assert.Len(t, m.Nodes, 12)
	assert.Equal(t, "cli-0", m.Nodes[0].Name)

	// a second run creates nothing new.
	before := srv.creates
	out, code = runCLI(t, "precreate", "--config", cfg, "--rate", "0")
	require.Equal(t, 0, code, out)
	assert.Equal(t, before, srv.creates, "resume must not create anything")

	// start: runs the precreated nodes and never creates a client or node.
	srv.mu.Lock()
	srv.requests = map[string]int{}
	srv.creates = 0
	srv.mu.Unlock()

	cmd := exec.CommandContext(t.Context(), os.Args[0], "start", "--config", cfg, "--use_precreated_nodes", "--interval", "1")
	cmd.Env = append(os.Environ(), "CHEF_LOAD_RUN_MAIN=1", "HOME="+t.TempDir())
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	require.NoError(t, cmd.Start())
	time.Sleep(8 * time.Second)
	require.NoError(t, cmd.Process.Signal(stopSignal))
	require.NoError(t, cmd.Wait())

	srv.mu.Lock()
	defer srv.mu.Unlock()
	assert.Contains(t, buf.String(), "nodes_file", "start logs the nodes file it uses")
	assert.Zero(t, srv.creates, "start must not create clients or nodes")
	assert.Zero(t, srv.requests["POST clients"])
	assert.Zero(t, srv.requests["POST nodes"])
	assert.Positive(t, srv.requests["PUT nodes"], "precreated nodes ran and saved themselves")
}

func TestCLI_StartWithMissingNodesFileFails(t *testing.T) {
	srv := newFakeServer(t)
	cfg := cliFixture(t, srv, 3, "")
	out, code := runCLI(t, "start", "--config", cfg, "--nodes_file", filepath.Join(t.TempDir(), "nope.jsonl"))
	assert.Equal(t, 1, code)
	assert.Contains(t, out, "cannot load nodes file")
}

func TestCLI_PrecreateRejectsBadLoadMode(t *testing.T) {
	srv := newFakeServer(t)
	cfg := cliFixture(t, srv, 3, "")
	data, err := os.ReadFile(cfg)
	require.NoError(t, err)
	bad := filepath.Join(filepath.Dir(cfg), "bad.toml")
	require.NoError(t, os.WriteFile(bad, []byte(strings.Replace(string(data), `load_mode = "legacy"`, `load_mode = "bogus"`, 1)), 0o600))

	out, code := runCLI(t, "precreate", "--config", bad, "--rate", "0")
	assert.Equal(t, 1, code)
	assert.Contains(t, out, "load_mode must be")
	assert.Empty(t, srv.nodes, "nothing may be created with an invalid config")
}

func TestCLI_PrecreatePerNodeKeysWritesKeysNextToConfig(t *testing.T) {
	srv := newFakeServer(t)
	cfg := cliFixture(t, srv, 5, "per_node_keys = true")

	out, code := runCLI(t, "precreate", "--config", cfg, "--rate", "0", "--concurrency", "4")
	require.Equal(t, 0, code, out)
	keyDir := filepath.Join(filepath.Dir(cfg), "cli-node-keys")
	for i := 0; i < 5; i++ {
		info, err := os.Stat(filepath.Join(keyDir, "cli-"+itoa(i)+".pem"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	assert.NotContains(t, out, "PRIVATE KEY")
	assert.Len(t, srv.clients, 5)
}
