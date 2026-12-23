package chef_load

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info.Mode().Perm()
}

func TestEnsureNodeKey_GeneratesAndReuses(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	path, created, err := ensureNodeKey(dir, "n-0", true)
	require.NoError(t, err)
	assert.True(t, created)
	assert.Equal(t, filepath.Join(dir, "n-0.pem"), path)
	assert.Equal(t, os.FileMode(0o600), fileMode(t, path))
	assert.Equal(t, os.FileMode(0o700), fileMode(t, dir))
	k, err := readNodePrivateKey(path)
	require.NoError(t, err)
	assert.Equal(t, 2048, k.N.BitLen())

	before, _ := os.ReadFile(path)
	path2, created2, err := ensureNodeKey(dir, "n-0", true)
	require.NoError(t, err)
	assert.False(t, created2, "an existing key is reused")
	assert.Equal(t, path, path2)
	after, _ := os.ReadFile(path)
	assert.True(t, bytes.Equal(before, after))

	// Another node gets a different key; no temp files are left behind.
	p3, _, err := ensureNodeKey(dir, "n-1", true)
	require.NoError(t, err)
	other, _ := os.ReadFile(p3)
	assert.False(t, bytes.Equal(before, other))
	entries, _ := os.ReadDir(dir)
	assert.Len(t, entries, 2)
}

func TestEnsureNodeKey_Errors(t *testing.T) {
	t.Run("missing key and create=false", func(t *testing.T) {
		_, _, err := ensureNodeKey(t.TempDir(), "n-0", false)
		require.Error(t, err)
	})
	t.Run("wrong mode is refused and left alone", func(t *testing.T) {
		dir := t.TempDir()
		path, _, err := ensureNodeKey(dir, "n-0", true)
		require.NoError(t, err)
		require.NoError(t, os.Chmod(path, 0o644))
		_, _, err = ensureNodeKey(dir, "n-0", true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mode 0644")
		assert.Equal(t, os.FileMode(0o644), fileMode(t, path))
	})
	t.Run("garbage content is refused and not overwritten", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "n-0.pem")
		require.NoError(t, os.WriteFile(path, []byte("not a key"), 0o600))
		_, _, err := ensureNodeKey(dir, "n-0", true)
		require.Error(t, err)
		got, _ := os.ReadFile(path)
		assert.Equal(t, "not a key", string(got))
	})
	t.Run("unwritable key dir", func(t *testing.T) {
		if os.Geteuid() == 0 || runtime.GOOS == "windows" {
			t.Skip("permissions are not enforced for this user")
		}
		parent := t.TempDir()
		require.NoError(t, os.Chmod(parent, 0o500))
		t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
		_, _, err := ensureNodeKey(filepath.Join(parent, "keys"), "n-0", true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "node_key_dir")
	})
	t.Run("node name cannot escape the directory", func(t *testing.T) {
		for _, name := range []string{"", "..", "../x", "a/b"} {
			_, _, err := ensureNodeKey(t.TempDir(), name, true)
			assert.Error(t, err, name)
		}
	})
}

func TestNodePublicKeyPEM(t *testing.T) {
	path, _, err := ensureNodeKey(t.TempDir(), "n-0", true)
	require.NoError(t, err)
	pub, err := nodePublicKeyPEM(path)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(pub, "-----BEGIN PUBLIC KEY-----"))
	assert.NotContains(t, pub, "PRIVATE")
}

func TestPrepareNodeKeys(t *testing.T) {
	dir := t.TempDir()
	names := make([]string, 40)
	for i := range names {
		names[i] = NodeName("pk", i)
	}
	gen, err := prepareNodeKeys(dir, names, true)
	require.NoError(t, err)
	assert.Equal(t, 40, gen)
	gen, err = prepareNodeKeys(dir, names, true)
	require.NoError(t, err)
	assert.Equal(t, 0, gen, "second pass reuses every key")

	_, err = prepareNodeKeys(dir, append(names, "pk-new"), false)
	require.Error(t, err, "create=false must not generate")
	_, statErr := os.Stat(filepath.Join(dir, "pk-new.pem"))
	assert.True(t, os.IsNotExist(statErr))
}

func TestResolveNodeKeyDir(t *testing.T) {
	d, err := ResolveNodeKeyDir("/x/keys", "/a/n.jsonl", "/c/cfg.toml", "p")
	require.NoError(t, err)
	assert.Equal(t, "/x/keys", d)
	d, _ = ResolveNodeKeyDir("", "/a/n.jsonl", "/c/cfg.toml", "p")
	assert.Equal(t, "/a/p-node-keys", d)
	d, _ = ResolveNodeKeyDir("", "", "/c/cfg.toml", "p")
	assert.Equal(t, "/c/p-node-keys", d)
	d, _ = ResolveNodeKeyDir("", "", "", "p")
	home, _ := os.UserHomeDir()
	assert.Equal(t, filepath.Join(home, "p-node-keys"), d)
}

func TestValidatePerNodeKeys(t *testing.T) {
	base := func() *Config {
		c := Default()
		c.RunChefClient, c.ChefServerURL = true, "https://c/organizations/o/"
		c.ClientName, c.ClientKey, c.NodeKeyDir = "admin", "/k", "/keys"
		return &c
	}
	off := base()
	off.NodeKeyDir, off.ChefServerCreatesClientKey = "", true
	require.NoError(t, ValidatePerNodeKeys(off))
	assert.True(t, off.ChefServerCreatesClientKey, "off mode changes nothing")

	on := base()
	on.PerNodeKeys = true
	require.NoError(t, ValidatePerNodeKeys(on))

	for name, mutate := range map[string]func(*Config){
		"no chef_server_url": func(c *Config) { c.RunChefClient, c.ChefServerURL = false, "" },
		"no client_name":     func(c *Config) { c.ClientName = "" },
		"no client_key":      func(c *Config) { c.ClientKey = "" },
		"no node_key_dir":    func(c *Config) { c.NodeKeyDir = "" },
	} {
		c := base()
		c.PerNodeKeys = true
		mutate(c)
		assert.Error(t, ValidatePerNodeKeys(c), name)
	}

	conflict := base()
	conflict.PerNodeKeys, conflict.ChefServerCreatesClientKey = true, true
	require.NoError(t, ValidatePerNodeKeys(conflict))
	assert.False(t, conflict.ChefServerCreatesClientKey, "per_node_keys wins")
}

func TestDefault_PerNodeKeysOff(t *testing.T) {
	c := Default()
	assert.False(t, c.PerNodeKeys)
	assert.Empty(t, c.NodeKeyDir)
}

func TestSharedTransport(t *testing.T) {
	adminKey := writeTestKey(t, t.TempDir())
	var transports []http.RoundTripper
	for i := 0; i < 4; i++ {
		path, _, err := ensureNodeKey(t.TempDir(), "st-node", true)
		require.NoError(t, err)
		c, err := getSharedAPIClient(fmt.Sprintf("st-node-%d", i), path, "https://shared.example/organizations/o/", 7)
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf("st-node-%d", i), c.Auth.ClientName)
		transports = append(transports, c.Client.Transport)
	}
	admin, err := getSharedAPIClient("st-admin", adminKey, "https://shared.example/organizations/o/", 7)
	require.NoError(t, err)
	transports = append(transports, admin.Client.Transport)
	for _, tr := range transports {
		assert.Same(t, transports[0], tr, "one transport for every identity")
	}

	// Same node asked twice: the cached client.
	path, _, _ := ensureNodeKey(t.TempDir(), "st-node", true)
	a, _ := getSharedAPIClient("st-same", path, "https://shared.example/organizations/o/", 7)
	b, _ := getSharedAPIClient("st-same", path, "https://shared.example/organizations/o/", 7)
	assert.Same(t, a.Client, b.Client)

	// Off mode is unchanged: one cached client per credentials with its own transport.
	o1, err := getAPIClient("st-off-1", adminKey, "https://shared.example/organizations/o/", 7)
	require.NoError(t, err)
	o2, err := getAPIClient("st-off-2", adminKey, "https://shared.example/organizations/o/", 7)
	require.NoError(t, err)
	assert.NotSame(t, o1.Client.Transport, transports[0])
	assert.NotSame(t, o1.Client.Transport, o2.Client.Transport)
	o1b, _ := getAPIClient("st-off-1", adminKey, "https://shared.example/organizations/o/", 7)
	assert.Same(t, o1.Client, o1b.Client)
}

// ---- fake Chef Server that verifies request signatures ----------------------

type signedReq struct{ user, method, path string }

type authServer struct {
	*httptest.Server
	mu       sync.Mutex
	keys     map[string]*rsa.PublicKey // requestor -> public key
	keyPEM   map[string]string
	nodes    map[string]map[string]interface{}
	acl      map[string]map[string][]string // node -> perm -> actors
	reqs     []signedReq
	bodies   []map[string]interface{} // POST clients bodies
	rejected []string
}

func newAuthServer(t *testing.T, adminKeyPath string) *authServer {
	t.Helper()
	s := &authServer{keys: map[string]*rsa.PublicKey{}, keyPEM: map[string]string{}, nodes: map[string]map[string]interface{}{}, acl: map[string]map[string][]string{}}
	priv, err := readNodePrivateKey(adminKeyPath)
	require.NoError(t, err)
	s.keys["admin"] = &priv.PublicKey
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.Close)
	return s
}

// verify recomputes the signed string of a v1.0 request and checks the
// signature with the public key of the claimed requestor.
func (s *authServer) verify(r *http.Request, body []byte) (string, bool) {
	user := r.Header.Get("X-Ops-Userid")
	pub := s.keys[user]
	if pub == nil {
		return user, false
	}
	hash := sha1.Sum(body) //nolint:gosec
	if r.Header.Get("X-Ops-Content-Hash") != base64.StdEncoding.EncodeToString(hash[:]) {
		return user, false
	}
	hp := sha1.Sum([]byte(r.URL.Path)) //nolint:gosec
	content := fmt.Sprintf("Method:%s\nHashed Path:%s\nX-Ops-Content-Hash:%s\nX-Ops-Timestamp:%s\nX-Ops-UserId:%s",
		r.Method, base64.StdEncoding.EncodeToString(hp[:]), r.Header.Get("X-Ops-Content-Hash"), r.Header.Get("X-Ops-Timestamp"), user)
	var sig strings.Builder
	for i := 1; r.Header.Get(fmt.Sprintf("X-Ops-Authorization-%d", i)) != ""; i++ {
		sig.WriteString(r.Header.Get(fmt.Sprintf("X-Ops-Authorization-%d", i)))
	}
	raw, err := base64.StdEncoding.DecodeString(sig.String())
	if err != nil {
		return user, false
	}
	m := new(big.Int).Exp(new(big.Int).SetBytes(raw), big.NewInt(int64(pub.E)), pub.N).Bytes()
	return user, bytes.HasSuffix(m, []byte(content)) && bytes.Contains(m, []byte{0xff, 0xff})
}

func (s *authServer) allowed(user, node, perm string) bool {
	if user == "admin" {
		return true
	}
	for _, a := range s.acl[node][perm] {
		if a == user {
			return true
		}
	}
	return false
}

func (s *authServer) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	user, ok := s.verify(r, body)
	path := strings.TrimPrefix(r.URL.Path, "/organizations/test/")
	s.reqs = append(s.reqs, signedReq{user, r.Method, path})
	if !ok {
		s.rejected = append(s.rejected, user+" "+r.Method+" "+path)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var in map[string]interface{}
	_ = json.Unmarshal(body, &in)
	parts := strings.Split(path, "/")
	switch {
	case r.Method == "POST" && path == "clients":
		if user != "admin" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		s.bodies = append(s.bodies, in)
		name := in["name"].(string)
		if _, exists := s.keys[name]; exists {
			w.WriteHeader(http.StatusConflict)
			return
		}
		pemStr, _ := in["public_key"].(string)
		pub, err := parsePublicKeyForTest(pemStr)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.keys[name], s.keyPEM[name] = pub, pemStr
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"uri":"x"}`))
	case len(parts) == 4 && parts[0] == "clients" && parts[2] == "keys" && r.Method == "GET":
		if p, ok := s.keyPEM[parts[1]]; ok {
			_ = json.NewEncoder(w).Encode(map[string]string{"public_key": p})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	case len(parts) == 4 && parts[0] == "clients" && parts[2] == "keys" && r.Method == "PUT":
		pemStr, _ := in["public_key"].(string)
		pub, err := parsePublicKeyForTest(pemStr)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.keys[parts[1]], s.keyPEM[parts[1]] = pub, pemStr
		_, _ = w.Write([]byte(`{}`))
	case r.Method == "GET" && strings.HasPrefix(path, "clients/"):
		if _, ok := s.keys[parts[1]]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"name":"x"}`))
	case r.Method == "POST" && path == "nodes":
		name := in["name"].(string)
		if _, exists := s.nodes[name]; exists {
			w.WriteHeader(http.StatusConflict)
			return
		}
		s.nodes[name] = in
		// The creator owns the node, as on a real server.
		s.acl[name] = map[string][]string{}
		for _, perm := range []string{"read", "update", "delete", "grant"} {
			s.acl[name][perm] = []string{user}
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"uri":"x"}`))
	case len(parts) == 3 && parts[0] == "nodes" && parts[2] == "_acl" && r.Method == "GET":
		out := map[string]interface{}{}
		for perm, actors := range s.acl[parts[1]] {
			out[perm] = map[string]interface{}{"actors": actors, "groups": []string{"admins"}}
		}
		_ = json.NewEncoder(w).Encode(out)
	case len(parts) == 4 && parts[0] == "nodes" && parts[2] == "_acl" && r.Method == "PUT":
		item, _ := in[parts[3]].(map[string]interface{})
		var actors []string
		for _, a := range item["actors"].([]interface{}) {
			actors = append(actors, a.(string))
		}
		s.acl[parts[1]][parts[3]] = actors
		_, _ = w.Write([]byte(`{}`))
	case len(parts) == 2 && parts[0] == "nodes":
		n, exists := s.nodes[parts[1]]
		perm := "read"
		if r.Method == "PUT" {
			perm = "update"
		}
		switch {
		case !exists:
			w.WriteHeader(http.StatusNotFound)
		case !s.allowed(user, parts[1], perm):
			w.WriteHeader(http.StatusForbidden)
		case r.Method == "PUT":
			s.nodes[parts[1]] = in
			_, _ = w.Write([]byte(`{}`))
		default:
			_ = json.NewEncoder(w).Encode(n)
		}
	default:
		_, _ = w.Write([]byte(`{}`))
	}
}

func (s *authServer) usersOf(method, path string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, r := range s.reqs {
		if r.method == method && r.path == path {
			out = append(out, r.user)
		}
	}
	return out
}

func (s *authServer) status(t *testing.T) {
	s.mu.Lock()
	defer s.mu.Unlock()
	assert.Empty(t, s.rejected, "every request must carry a valid signature of its claimed identity")
}

func perNodeTestConfig(t *testing.T, srv *authServer, numNodes int) *Config {
	t.Helper()
	cfg := testPrecreateConfig(t, &fakeChefServer{Server: srv.Server}, numNodes)
	cfg.PerNodeKeys = true
	cfg.NodeKeyDir = filepath.Join(t.TempDir(), "keys")
	return cfg
}

func TestPrecreate_PerNodeKeys(t *testing.T) {
	dir := t.TempDir()
	adminKey := writeTestKey(t, dir)
	srv := newAuthServer(t, adminKey)
	cfg := perNodeTestConfig(t, srv, 12)
	cfg.ClientKey = adminKey
	cfg.ChefServerCreatesClientKey = true // overridden by per_node_keys

	res, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, 12, res.Created)
	assert.Equal(t, 0, res.Failed)
	srv.status(t)

	for i := 0; i < 12; i++ {
		name := NodeName("pc", i)
		keyPath := filepath.Join(cfg.NodeKeyDir, name+".pem")
		assert.Equal(t, os.FileMode(0o600), fileMode(t, keyPath))
		want, err := nodePublicKeyPEM(keyPath)
		require.NoError(t, err)
		assert.Equal(t, want, srv.keyPEM[name], "the client has the node's public key")
		assert.Equal(t, []string{name}, srv.acl[name]["update"], "the node's client owns its node")
	}
	for _, b := range srv.bodies {
		assert.NotContains(t, b, "create_key")
		assert.Equal(t, false, b["admin"])
	}
	// The admin created the clients, the nodes themselves created the nodes.
	assert.Equal(t, 12, len(srv.usersOf("POST", "clients")))
	for _, u := range srv.usersOf("POST", "clients") {
		assert.Equal(t, "admin", u)
	}
	creators := srv.usersOf("POST", "nodes")
	sort.Strings(creators)
	assert.Len(t, creators, 12)
	for _, u := range creators {
		assert.True(t, strings.HasPrefix(u, "pc-"), u)
	}

	// A rerun reuses the keys and changes nothing on the server.
	before, _ := os.ReadFile(filepath.Join(cfg.NodeKeyDir, "pc-3.pem"))
	res, err = Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, 12, res.Existed)
	after, _ := os.ReadFile(filepath.Join(cfg.NodeKeyDir, "pc-3.pem"))
	assert.True(t, bytes.Equal(before, after))
	srv.status(t)
}

// A node the admin created earlier (without per_node_keys) is not writable by
// its own client until the ACL is extended.
func TestPrecreate_PerNodeKeys_ExistingAdminOwnedNodeAndStaleKey(t *testing.T) {
	adminKey := writeTestKey(t, t.TempDir())
	srv := newAuthServer(t, adminKey)
	cfg := perNodeTestConfig(t, srv, 1)
	cfg.ClientKey = adminKey

	// Earlier precreate: client with some other key, node owned by admin.
	other := writeTestKey(t, t.TempDir())
	otherPub, err := nodePublicKeyPEM(other)
	require.NoError(t, err)
	pub, _ := parsePublicKeyForTest(otherPub)
	srv.keys["pc-0"], srv.keyPEM["pc-0"] = pub, otherPub
	srv.nodes["pc-0"] = map[string]interface{}{"name": "pc-0"}
	srv.acl["pc-0"] = map[string][]string{"read": {"admin"}, "update": {"admin"}}

	res, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, 0, res.Failed)
	srv.status(t)

	mine, _ := nodePublicKeyPEM(filepath.Join(cfg.NodeKeyDir, "pc-0.pem"))
	assert.Equal(t, mine, srv.keyPEM["pc-0"], "stale server key replaced by the node's key")
	assert.Equal(t, []string{"admin", "pc-0"}, srv.acl["pc-0"]["update"])
	assert.Equal(t, []string{"admin", "pc-0"}, srv.acl["pc-0"]["read"])
}

func TestPrecreate_PerNodeKeys_BadKeyDirFailsTheNode(t *testing.T) {
	adminKey := writeTestKey(t, t.TempDir())
	srv := newAuthServer(t, adminKey)
	cfg := perNodeTestConfig(t, srv, 2)
	cfg.ClientKey = adminKey
	require.NoError(t, os.MkdirAll(cfg.NodeKeyDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cfg.NodeKeyDir, "pc-1.pem"), []byte("garbage"), 0o600))

	res, err := Precreate(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, 1, res.Failed)
	assert.Equal(t, 1, res.Created)
	assert.NotContains(t, srv.keys, "pc-1", "no client is created for a node without a usable key")
}

func TestPrecreate_PerNodeKeys_NeedsClientCredentials(t *testing.T) {
	cfg := Default()
	cfg.PerNodeKeys = true
	_, err := Precreate(context.Background(), &cfg)
	require.Error(t, err)
}

// ---- full simulated chef-client runs ---------------------------------------

func runNodes(t *testing.T, cfg *Config, names []string, firstRun bool) {
	t.Helper()
	requests := make(chan *request, 1000)
	go func() {
		for range requests {
		}
	}()
	done := make(chan int, len(names))
	for i, n := range names {
		ChefClientRun(cfg, runner{NodeName: n, FirstRun: firstRun}, requests, done, uint32(i)) //nolint:gosec
		<-done
	}
	close(requests)
}

func runTestConfig(t *testing.T, srv *authServer, adminKey string) *Config {
	t.Helper()
	cfg := Default()
	cfg.RunChefClient = true
	cfg.LogFile = filepath.Join(t.TempDir(), "l.log")
	cfg.ChefServerURL = srv.URL + "/organizations/test/"
	cfg.ClientName, cfg.ClientKey = "admin", adminKey
	cfg.LoadMode = "legacy"
	cfg.NumNodes = 3
	cfg.EnableReporting = true
	cfg.DownloadCookbooks = "never"
	return &cfg
}

func TestChefClientRun_PerNodeKeysSignAsTheNode(t *testing.T) {
	lines := captureLog(t)
	adminKey := writeTestKey(t, t.TempDir())
	srv := newAuthServer(t, adminKey)
	cfg := runTestConfig(t, srv, adminKey)
	cfg.PerNodeKeys = true
	cfg.NodeKeyDir = filepath.Join(t.TempDir(), "keys")
	names := []string{"run-0", "run-1", "run-2"}

	runNodes(t, cfg, names, true)
	srv.status(t)

	for _, n := range names {
		assert.Contains(t, srv.keyPEM, n, "client created with its public key")
		for _, r := range srv.reqs {
			switch {
			case r.method == "POST" && r.path == "clients":
				assert.Equal(t, "admin", r.user)
			case strings.Contains(r.path, n) || r.user == n:
				assert.Equal(t, n, r.user, "%s %s must be signed by the node itself", r.method, r.path)
			}
		}
		assert.Equal(t, []string{n, n}, append(srv.usersOf("GET", "nodes/"+n), srv.usersOf("PUT", "nodes/"+n)...), "node GET and PUT as the node")
		assert.Contains(t, srv.usersOf("POST", "nodes"), n, "node created by its own client")
	}
	assert.Equal(t, names, srv.usersOf("POST", "nodes"))
	for _, r := range srv.reqs {
		if r.method != "POST" || r.path != "clients" {
			assert.NotEqual(t, "admin", r.user, "%s %s must not use the shared identity", r.method, r.path)
		}
	}
	// 3 distinct requestors, plus the admin that creates clients.
	seen := map[string]bool{}
	for _, r := range srv.reqs {
		seen[r.user] = true
	}
	assert.Len(t, seen, 4)

	// A later run (not first, no creation) reuses the key and still works.
	srv.mu.Lock()
	srv.reqs = nil
	srv.mu.Unlock()
	runNodes(t, cfg, names, false)
	srv.status(t)
	assert.Equal(t, []string{"run-0"}, srv.usersOf("PUT", "nodes/run-0"))

	var ended []map[string]interface{}
	for _, l := range lines() {
		if l["msg"] == RunEndedMsg {
			ended = append(ended, l)
		}
	}
	require.Len(t, ended, 6)
	assert.Equal(t, "run-0", ended[0]["identity"])
	assert.Equal(t, true, ended[0]["per_node_keys"])
	assert.NotContains(t, fmt.Sprint(ended), "PRIVATE")
}

func TestChefClientRun_PerNodeKeysMissingKeyAbortsRun(t *testing.T) {
	lines := captureLog(t)
	adminKey := writeTestKey(t, t.TempDir())
	srv := newAuthServer(t, adminKey)
	cfg := runTestConfig(t, srv, adminKey)
	cfg.PerNodeKeys = true
	cfg.NodeKeyDir = t.TempDir()
	cfg.SkipClientCreation = true // precreated: keys must already exist

	runNodes(t, cfg, []string{"absent-0"}, false)
	assert.Empty(t, srv.reqs, "no request without a key")
	var ended map[string]interface{}
	for _, l := range lines() {
		if l["msg"] == RunEndedMsg {
			ended = l
		}
	}
	require.NotNil(t, ended)
	assert.Equal(t, "aborted", ended["outcome"])
}

// Off: every request is signed with the shared client, the client body is the
// one it always was and no key files appear.
func TestChefClientRun_OffModeUnchanged(t *testing.T) {
	lines := captureLog(t)
	adminKey := writeTestKey(t, t.TempDir())
	srv := newAuthServer(t, adminKey)
	cfg := runTestConfig(t, srv, adminKey)
	keyDir := filepath.Join(t.TempDir(), "keys")
	cfg.NodeKeyDir = keyDir // ignored while per_node_keys is false

	// With the shared key the fake server accepts the node name too.
	runNodes(t, cfg, []string{"off-0"}, true)
	srv.status(t)

	srv.mu.Lock()
	defer srv.mu.Unlock()
	require.NotEmpty(t, srv.reqs)
	for _, r := range srv.reqs {
		assert.Equal(t, "admin", r.user, "%s %s", r.method, r.path)
	}
	require.Len(t, srv.bodies, 1)
	assert.Equal(t, map[string]interface{}{"admin": false, "name": "off-0", "validator": false}, srv.bodies[0])
	_, err := os.Stat(keyDir)
	assert.True(t, os.IsNotExist(err))
	for _, l := range lines() {
		if l["msg"] == RunEndedMsg {
			assert.Equal(t, "admin", l["identity"])
			assert.Equal(t, false, l["per_node_keys"])
		}
	}
}

func parsePublicKeyForTest(p string) (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(p))
	if block == nil {
		return nil, fmt.Errorf("no PEM")
	}
	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	rk, ok := k.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("not RSA")
	}
	return rk, nil
}
