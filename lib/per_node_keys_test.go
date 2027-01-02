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
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"testing"

	log "github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func perNodeKeysConfig(t *testing.T, srv *fakeChefServer, n int) *Config {
	cfg := testPrecreateConfig(t, srv, n)
	cfg.PerNodeKeys = true
	return cfg
}

func TestPrecreate_PerNodeKeys_ManifestV2(t *testing.T) {
	for _, apiVersion := range []int{0, 1, 2} { // v0 response shape differs from v1/v2
		t.Run(fmt.Sprint("api", apiVersion), func(t *testing.T) {
			srv := newFakeChefServer(t)
			cfg := perNodeKeysConfig(t, srv, 4)
			cfg.ServerAPIVersion = apiVersion
			require.False(t, cfg.ChefServerCreatesClientKey, "per_node_keys must imply create_key by itself")

			_, err := Precreate(context.Background(), cfg)
			require.NoError(t, err)

			m, err := ReadManifest(cfg.NodesFile)
			require.NoError(t, err)
			assert.Equal(t, 2, m.Header.Version)
			require.Len(t, m.Nodes, 4)

			store, err := openNodeKeyStore(cfg, m.Nodes)
			require.NoError(t, err)
			for i := range m.Nodes {
				n := &m.Nodes[i]
				assert.True(t, n.HasKey())
				assert.Empty(t, n.PrivateKey, "ReadManifest must not retain key material")
				sg, err := store.signerFor(n)
				require.NoError(t, err)
				assert.True(t, srv.clientKeys[n.Name].Equal(&sg.key.PublicKey), n.Name)
				assert.Equal(t, n.Name, sg.userID)
			}

			if st, err := os.Stat(cfg.NodesFile); assert.NoError(t, err) && runtime.GOOS != "windows" {
				assert.Equal(t, os.FileMode(0o600), st.Mode().Perm())
			}
		})
	}
}

func TestPrecreate_PerNodeKeys_ExistingFileBecomes0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	srv := newFakeChefServer(t)
	cfg := perNodeKeysConfig(t, srv, 2)
	cfg.PerNodeKeys = false
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(cfg.NodesFile, 0o644))
	cfg.PerNodeKeys, cfg.NumNodes = true, 3
	_, err = Precreate(context.Background(), cfg)
	require.NoError(t, err)
	st, err := os.Stat(cfg.NodesFile)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), st.Mode().Perm())
}

func TestPrecreate_PerNodeKeys_ExistingClientHasNoKey(t *testing.T) {
	for _, verify := range []bool{true, false} {
		srv := newFakeChefServer(t)
		srv.clients["pc-1"] = true // created earlier by someone else: its key is unknown
		cfg := perNodeKeysConfig(t, srv, 4)
		cfg.PrecreateVerify = verify

		_, err := Precreate(context.Background(), cfg)
		require.NoError(t, err)
		assert.NotContains(t, srv.clientKeys, "pc-1", "an existing client's key must never be rotated")

		m, err := ReadManifest(cfg.NodesFile)
		require.NoError(t, err)
		require.Len(t, m.Nodes, 4)
		assert.False(t, m.Nodes[1].HasKey())
		assert.True(t, m.Nodes[0].HasKey())

		_, err = openNodeKeyStore(cfg, m.Nodes)
		require.ErrorContains(t, err, "1 of 4 nodes")
		assert.ErrorContains(t, err, "pc-1")
		assert.ErrorContains(t, err, "Delete those clients")

		// Start fails fast, before running anything.
		cfg.UsePrecreatedNodes = true
		cfg.RunChefClient = true
		require.ErrorContains(t, Start(cfg), "pc-1")

		// After the client is deleted, precreate gets a key for it.
		delete(srv.clients, "pc-1")
		_, err = Precreate(context.Background(), cfg)
		require.NoError(t, err)
		m, err = ReadManifest(cfg.NodesFile)
		require.NoError(t, err)
		require.Len(t, m.Nodes, 4)
		for _, n := range m.Nodes {
			assert.True(t, n.HasKey(), n.Name)
		}
		_, err = openNodeKeyStore(cfg, m.Nodes)
		require.NoError(t, err)
	}
}

func TestPrecreate_KeysKeptWhenPerNodeKeysOff(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := perNodeKeysConfig(t, srv, 3)
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	before, err := os.ReadFile(cfg.NodesFile)
	require.NoError(t, err)

	cfg.PerNodeKeys = false
	cfg.NumNodes = 5
	_, err = Precreate(context.Background(), cfg)
	require.NoError(t, err)
	after, err := os.ReadFile(cfg.NodesFile)
	require.NoError(t, err)
	assert.True(t, bytes.HasPrefix(after, before), "existing lines, keys included, must be untouched")

	m, err := ReadManifest(cfg.NodesFile)
	require.NoError(t, err)
	require.Len(t, m.Nodes, 5)
	assert.True(t, m.Nodes[2].HasKey())
	assert.False(t, m.Nodes[3].HasKey())
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(cfg.NodesFile)
		assert.Equal(t, os.FileMode(0o600), st.Mode().Perm(), "a file holding keys stays private")
	}
}

func TestPrecreate_PerNodeKeysOffDoesNotStoreKeys(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := testPrecreateConfig(t, srv, 2)
	cfg.ChefServerCreatesClientKey = true
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	raw, _ := os.ReadFile(cfg.NodesFile)
	assert.NotContains(t, string(raw), "private_key")
}

func TestReadManifest_V1StillReadable(t *testing.T) {
	path := t.TempDir() + "/v1-nodes.jsonl"
	content := `{"type":"header","version":1,"node_name_prefix":"p","chef_server_url":"https://x/organizations/o/"}` + "\n" +
		`{"type":"node","name":"p-0","index":0,"mode":"legacy","environment":"_default"}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	m, err := ReadManifest(path)
	require.NoError(t, err)
	require.Len(t, m.Nodes, 1)
	assert.False(t, m.Nodes[0].HasKey())

	srv := newFakeChefServer(t)
	cfg := perNodeKeysConfig(t, srv, 1)
	cfg.NodesFile = path
	cfg.NodeNamePrefix = "p"
	cfg.ChefServerURL = "https://x/organizations/o/"
	_, err = Precreate(context.Background(), cfg)
	assert.ErrorContains(t, err, "cannot hold keys")
}

func TestPerNodeKeys_EndToEnd_RunsSignAsTheNode(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := perNodeKeysConfig(t, srv, 3)
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	m, err := ReadManifest(cfg.NodesFile)
	require.NoError(t, err)

	// From now on only the nodes' own signatures are accepted (admin is not a
	// known client), and each is verified with that node's public key.
	srv.mu.Lock()
	srv.requireClientSigs = true
	srv.seen = map[string]int{}
	srv.mu.Unlock()

	cfg.SkipClientCreation = true
	cfg.Interval = 1
	keys, err := openNodeKeyStore(cfg, m.Nodes)
	require.NoError(t, err)
	requests := make(chan *request, 1000)
	for i := range m.Nodes {
		done := make(chan int, 1)
		ChefClientRun(cfg, runner{NodeName: m.Nodes[i].Name, Spec: &m.Nodes[i], Keys: keys}, requests, done, uint32(i))
		<-done
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	for _, n := range []string{"pc-0", "pc-1", "pc-2"} {
		assert.Equal(t, 1, srv.seen[n+" GET nodes/"+n], n)
		assert.Equal(t, 1, srv.seen[n+" GET policy_groups/prod/policies/base"], n)
		assert.GreaterOrEqual(t, srv.seen[n+" POST data-collector"], 1, "data-collector on the Chef Server is signed as the node")
	}
	for k := range srv.seen {
		assert.NotContains(t, k, "admin", "no request may use the shared client identity")
	}
}

// The real-server bug this guards: a node created by the admin identity lets
// its own client GET but not PUT (403), so precreate must create the node as
// the node itself.
func TestPerNodeKeys_NodesCreatedByTheirOwnIdentity(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := perNodeKeysConfig(t, srv, 3)
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	for _, n := range []string{"pc-0", "pc-1", "pc-2"} {
		assert.Equal(t, n, srv.nodeCreator[n], "node must be created signed as itself")
		assert.Equal(t, 1, srv.seen["admin POST clients"]/3+srv.seen[n+" POST clients"], "clients stay admin-signed")
	}

	m, err := ReadManifest(cfg.NodesFile)
	require.NoError(t, err)
	cfg.SkipClientCreation = true
	keys, err := openNodeKeyStore(cfg, m.Nodes)
	require.NoError(t, err)
	for i := range m.Nodes {
		done := make(chan int, 1)
		ChefClientRun(cfg, runner{NodeName: m.Nodes[i].Name, Spec: &m.Nodes[i], Keys: keys}, make(chan *request, 1000), done, uint32(i))
		<-done
		assert.Equal(t, 200, srv.putStatus[m.Nodes[i].Name], m.Nodes[i].Name)
	}
}

func TestPerNodeKeys_AdminCreatedNodeRejectsItsClient(t *testing.T) {
	// Proves the fake models the ACL: had the node been admin-created, the
	// node's own PUT would be refused.
	srv := newFakeChefServer(t)
	cfg := perNodeKeysConfig(t, srv, 1)
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	srv.nodeCreator["pc-0"] = "admin"

	m, err := ReadManifest(cfg.NodesFile)
	require.NoError(t, err)
	cfg.SkipClientCreation = true
	keys, err := openNodeKeyStore(cfg, m.Nodes)
	require.NoError(t, err)
	done := make(chan int, 1)
	ChefClientRun(cfg, runner{NodeName: "pc-0", Spec: &m.Nodes[0], Keys: keys}, make(chan *request, 1000), done, 0)
	<-done
	assert.Equal(t, 403, srv.putStatus["pc-0"])
}

func TestPerNodeKeys_ExistingAdminNodeWarns(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	srv := newFakeChefServer(t)
	srv.nodes["pc-0"] = map[string]interface{}{"name": "pc-0", "chef_environment": "_default", "run_list": []string{}}
	srv.nodeCreator["pc-0"] = "admin"
	cfg := perNodeKeysConfig(t, srv, 1)
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Contains(t, logs.String(), "was not created by its own client")
	assert.Equal(t, "admin", srv.nodeCreator["pc-0"], "existing nodes are left untouched")
}

func TestPerNodeKeys_NodePostRetriesWithNodeSigner(t *testing.T) {
	withFastRetries(t)
	srv := newFakeChefServer(t)
	srv.failFirst.Store(2)
	srv.failStatus = 503
	cfg := perNodeKeysConfig(t, srv, 1)
	res, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, 0, res.Failed)
	assert.Equal(t, "pc-0", srv.nodeCreator["pc-0"])
	assert.Equal(t, 3, srv.seen["pc-0 POST nodes"], "two 503s then success, all signed as the node")
}

func TestPerNodeKeys_ResumeCreatesNodeFromManifestKey(t *testing.T) {
	// The node vanished after precreate (verify off so it is re-POSTed); the
	// key comes back from the nodes file and still signs the POST.
	srv := newFakeChefServer(t)
	cfg := perNodeKeysConfig(t, srv, 2)
	cfg.PrecreateVerify = false
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	delete(srv.nodes, "pc-1")
	delete(srv.nodeCreator, "pc-1")
	_, err = Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, "pc-1", srv.nodeCreator["pc-1"])
}

func TestPerNodeKeys_EndToEnd_OffKeepsSharedIdentity(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := testPrecreateConfig(t, srv, 1)
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	m, err := ReadManifest(cfg.NodesFile)
	require.NoError(t, err)
	srv.seen = map[string]int{}
	cfg.SkipClientCreation = true
	done := make(chan int, 1)
	ChefClientRun(cfg, runner{NodeName: "pc-0", Spec: &m.Nodes[0]}, make(chan *request, 100), done, 0)
	<-done
	assert.Equal(t, 1, srv.seen["admin GET nodes/pc-0"])
}

func TestNodeKeyStore_LRUEviction(t *testing.T) {
	srv := newFakeChefServer(t)
	cfg := perNodeKeysConfig(t, srv, 3)
	cfg.PerNodeKeysCacheSize = 2
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	m, err := ReadManifest(cfg.NodesFile)
	require.NoError(t, err)
	store, err := openNodeKeyStore(cfg, m.Nodes)
	require.NoError(t, err)

	s0, _ := store.signerFor(&m.Nodes[0])
	s1, _ := store.signerFor(&m.Nodes[1])
	again, _ := store.signerFor(&m.Nodes[0]) // hit; pc-1 is now least recently used
	assert.Same(t, s0, again)
	_, _ = store.signerFor(&m.Nodes[2]) // evicts pc-1
	assert.Equal(t, 2, store.lru.Len())
	assert.NotContains(t, store.idx, "pc-1")
	assert.Contains(t, store.idx, "pc-0")
	s1b, err := store.signerFor(&m.Nodes[1]) // reloaded from the file
	require.NoError(t, err)
	assert.NotSame(t, s1, s1b)
	assert.True(t, s1.key.Equal(s1b.key))
	assert.Equal(t, 2, store.lru.Len())
}

func TestPerNodeKeys_Validation(t *testing.T) {
	cfg := Default()
	cfg.PerNodeKeys = true
	cfg.RunChefClient = true
	assert.ErrorContains(t, validatePerNodeKeysForStart(&cfg), "requires a nodes file")
	cfg.NodesFile = "f"
	assert.NoError(t, validatePerNodeKeysForStart(&cfg))
	cfg.RunChefClient = false
	assert.ErrorContains(t, validatePerNodeKeysForStart(&cfg), "chef_server_url")
	cfg.PerNodeKeys = false
	cfg.NodesFile = ""
	assert.NoError(t, validatePerNodeKeysForStart(&cfg))

	assert.False(t, Default().PerNodeKeys)
	assert.Equal(t, DefaultPerNodeKeysCacheSize, Default().PerNodeKeysCacheSize)
	old := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w
	PrintSampleConfig()
	os.Stdout = old
	require.NoError(t, w.Close())
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	assert.Contains(t, buf.String(), "# per_node_keys = false")
	assert.Contains(t, buf.String(), "# per_node_keys_cache_size = 1024")
}

func TestClientKeyResponse_Errors(t *testing.T) {
	_, err := (&clientKeyResponse{}).encodedKey()
	assert.ErrorContains(t, err, "no private key")
	secret := "SECRETSECRETSECRET"
	r := &clientKeyResponse{PrivateKey: "-----BEGIN RSA PRIVATE KEY-----\n" + base64.StdEncoding.EncodeToString([]byte(secret)) + "\n-----END RSA PRIVATE KEY-----\n"}
	_, err = r.encodedKey()
	require.Error(t, err)
	assert.NotContains(t, err.Error(), secret)
	assert.NotContains(t, err.Error(), base64.StdEncoding.EncodeToString([]byte(secret)))
}

func TestPerNodeKeys_NoKeyMaterialInLogsOrErrors(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	srv := newFakeChefServer(t)
	srv.clients["pc-1"] = true
	cfg := perNodeKeysConfig(t, srv, 3)
	_, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	m, err := ReadManifest(cfg.NodesFile)
	require.NoError(t, err)
	_, storeErr := openNodeKeyStore(cfg, m.Nodes)
	require.Error(t, storeErr)

	raw, err := os.ReadFile(cfg.NodesFile)
	require.NoError(t, err)
	var rec struct {
		PrivateKey string `json:"private_key"`
	}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if bytes.Contains(line, []byte(`"pc-0"`)) {
			require.NoError(t, json.Unmarshal(line, &rec))
		}
	}
	require.Greater(t, len(rec.PrivateKey), 1000)
	needle := rec.PrivateKey[100:140] // inside the base64 DER (and the PEM body, modulo line breaks)

	reqLog, err := os.ReadFile(cfg.LogFile)
	require.NoError(t, err)
	for name, text := range map[string]string{"log": logs.String(), "request log": string(reqLog), "error": storeErr.Error()} {
		assert.NotContains(t, text, needle, name)
		assert.NotContains(t, text, "PRIVATE KEY", name)
		assert.NotContains(t, text, "private_key", name)
	}
}

// fakeKeyManifest writes a nodes file with n nodes that cycle through a few
// real keys (generating 20k RSA keys would take minutes).
func fakeKeyManifest(tb testing.TB, path string, n int) {
	tb.Helper()
	var ders []string
	for i := 0; i < 8; i++ {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(tb, err)
		ders = append(ders, base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PrivateKey(k)))
	}
	var b bytes.Buffer
	b.WriteString(`{"type":"header","version":2,"node_name_prefix":"big","chef_server_url":"https://x/organizations/o/"}` + "\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, `{"type":"node","name":"big-%d","index":%d,"mode":"policyfile","policy_name":"base","policy_group":"prod","private_key":%q}`+"\n", i, i, ders[i%len(ders)])
	}
	require.NoError(tb, os.WriteFile(path, b.Bytes(), 0o600))
}

func heapInUse() uint64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

// TestReadManifest_20kKeysMemory checks that the keys are not held in memory:
// the file is about 34 MB, the heap after reading it is a few MB.
func TestReadManifest_20kKeysMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	path := t.TempDir() + "/big-nodes.jsonl"
	const n = 20000
	fakeKeyManifest(t, path, n)
	st, _ := os.Stat(path)

	before := heapInUse()
	m, err := ReadManifest(path)
	require.NoError(t, err)
	after := heapInUse()
	require.Len(t, m.Nodes, n)

	cfg := Default()
	cfg.NodesFile = path
	cfg.PerNodeKeysCacheSize = 1024
	store, err := openNodeKeyStore(&cfg, m.Nodes)
	require.NoError(t, err)
	for i := range 3000 { // more than the cache holds
		_, err := store.signerFor(&m.Nodes[i])
		require.NoError(t, err)
	}
	withCache := heapInUse()
	assert.Equal(t, 1024, store.lru.Len())

	t.Logf("file %d KB (%d B/node); heap after ReadManifest of %d nodes: %d KB; with 1024 parsed signers: %d KB (%d B/signer)",
		st.Size()>>10, st.Size()/n, n, (after-before)>>10, (withCache-before)>>10, (withCache-after)/1024)
	assert.Less(t, after-before, uint64(st.Size()/4), "manifest keys must not stay in memory")
	runtime.KeepAlive(m)
	runtime.KeepAlive(store)
}

func BenchmarkNodeKeyStore(b *testing.B) {
	path := b.TempDir() + "/big-nodes.jsonl"
	fakeKeyManifest(b, path, 2048)
	m, err := ReadManifest(path)
	require.NoError(b, err)
	cfg := Default()
	cfg.NodesFile = path
	cfg.PerNodeKeysCacheSize = 1024
	store, err := openNodeKeyStore(&cfg, m.Nodes)
	require.NoError(b, err)

	b.Run("miss_read_and_parse", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := store.load(&m.Nodes[i%len(m.Nodes)]); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("hit", func(b *testing.B) {
		_, _ = store.signerFor(&m.Nodes[0])
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := store.signerFor(&m.Nodes[0]); err != nil {
				b.Fatal(err)
			}
		}
	})
}
