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
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chef/chef"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Golden vectors from chef_authn test/chef_authn_tests.erl (key test/private_key,
// copied to testdata; user "spec-user", POST /organizations/clownco, body
// "Spec Body", time 2009-01-01T12:00:00Z). RSA PKCS#1 v1.5 signatures are
// deterministic, so our output must match byte for byte.
const (
	goldenSig10 = "jVHrNniWzpbez/eGWjFnO6lINRIuKOg40ZTIQudcFe47Z9e/HvrszfVXlKG4NMzYZgyooSvU85qkIUmKuCqgG2AIlvYa2Q/2ctrMhoaHhLOCWWoqYNMaEqPc3tKHE+CfvP+WuPdWk4jv4wpIkAz6ZLxToxcGhXmZbXpk56YTmqgBW2cbbw4OIWPZDHSiPcw//AYNgW1CCDptt+UFuaFYbtqZegcBd2n/jzcWODA7zL4KWEUy9q4rlh/+1tBReg60QdsmDRsw/cdO1GZrKtuCwbuD4+nbRdVBKv72rqHX9cu0utju9jzczCyB+sSAQWrxSsXB/b8vV2qs0l4VD2ML+w=="
	goldenSig11 = "UfZD9dRz6rFu6LbP5Mo1oNHcWYxpNIcUfFCffJS1FQa0GtfU/vkt3/O5HuCM1wIFl/U0f5faH9EWpXWY5NwKR031Myxcabw4t4ZLO69CIh/3qx1XnjcZvt2wc2R9bx/43IWA/r8w8Q6decuu0f6ZlNheJeJhaYPI8piX/aH+uHBH8zTACZu8vMnl5MF3/OIlsZc8cemq6eKYstp8a8KYq9OmkB5IXIX6qVMJHA6fRvQEB/7j281Q7oI/O+lE8AmVyBbwruPb7Mp6s4839eYiOdjbDwFjYtbS3XgAjrHlaD7WFDlbAG7H8Dmvo+wBxmtNkszhzbBnEYtuwQqT8nM/8A=="
	goldenSig13 = "FZOmXAyOBAZQV/uw188iBljBJXOm+m8xQ/8KTGLkgGwZNcRFxk1m953XjE3WVGy1dFT76KeaNWmPCNtDmprfH2na5UZFtfLIKrPv7xm80V+lzEzTd9WBwsfP42dZ9N+V9I5SVfcL/lWrrlpdybfceJC5jOcP5tzfJXWUITwb6Z3Erg3DU3UhH9h9E0qWlYGqmiNCVrBnpe6Si1gU/Jl+rXlRSNbLJ4GlArAPuL976iTYJTzEMmbLUIm3JRYi00Yb01IUCCKdI90vUq1HHNtlTEu93YZfQaJwRxXlGkCNwIJefy49QzaCIEu1XiOx5Jn+4GmkrZch/RrK9VzQWXgs+w=="
)

func joinAuthHeaders(h http.Header) string {
	var sb strings.Builder
	for i := 1; ; i++ {
		v := h.Get(fmt.Sprintf("X-Ops-Authorization-%d", i))
		if v == "" {
			break
		}
		sb.WriteString(v)
	}
	return sb.String()
}

func TestSigner_GoldenVectors(t *testing.T) {
	pemBytes, err := os.ReadFile(filepath.Join("testdata", "chef_authn_test_key.pem"))
	require.NoError(t, err)
	when := time.Date(2009, 1, 1, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		version, sig, signHeader, contentHash string
	}{
		{"1.0", goldenSig10, "algorithm=sha1;version=1.0;", "DFteJZPVv6WKdQmMqZUQUumUyRs="},
		{"1.1", goldenSig11, "algorithm=sha1;version=1.1;", "DFteJZPVv6WKdQmMqZUQUumUyRs="},
		// chef_authn_tests.erl signs 1.3 with X-Ops-Server-API-Version 1
		{"1.3", goldenSig13, "algorithm=sha256;version=1.3;", "hDlKNZhIhgso3Fs0S0pZwJ0xyBWtR1RBaeHs1DrzOho="},
	} {
		t.Run(tc.version, func(t *testing.T) {
			s, err := newRequestSigner(pemBytes, "spec-user", tc.version, 1)
			require.NoError(t, err)
			s.now = func() time.Time { return when }
			req, err := http.NewRequestWithContext(context.Background(), "POST", "https://chef.example.com/organizations/clownco", bytes.NewReader([]byte("Spec Body")))
			require.NoError(t, err)
			require.NoError(t, s.sign(req, "19.4.46"))
			assert.Equal(t, tc.sig, joinAuthHeaders(req.Header))
			assert.Equal(t, tc.signHeader, req.Header.Get("X-Ops-Sign"))
			assert.Equal(t, tc.contentHash, req.Header.Get("X-Ops-Content-Hash"))
			assert.Equal(t, "2009-01-01T12:00:00Z", req.Header.Get("X-Ops-Timestamp"))
			assert.Equal(t, "spec-user", req.Header.Get("X-Ops-Userid"), "plain user id in the header even for 1.1")
		})
	}
}

func b64sha1(s string) string {
	sum := sha1.Sum([]byte(s)) //nolint:gosec
	return base64.StdEncoding.EncodeToString(sum[:])
}

func b64sha256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// verifyRequest is an independent implementation of the server side check.
func verifyRequest(t *testing.T, pub *rsa.PublicKey, req *http.Request, body, version string, apiVersion int) {
	t.Helper()
	user := req.Header.Get("X-Ops-Userid")
	ts := req.Header.Get("X-Ops-Timestamp")
	path := req.URL.Path
	sig, err := base64.StdEncoding.DecodeString(joinAuthHeaders(req.Header))
	require.NoError(t, err)

	var canonical string
	switch version {
	case "1.0", "1.1":
		u := user
		if version == "1.1" {
			u = b64sha1(user)
		}
		canonical = "Method:" + req.Method + "\nHashed Path:" + b64sha1(path) + "\nX-Ops-Content-Hash:" + b64sha1(body) +
			"\nX-Ops-Timestamp:" + ts + "\nX-Ops-UserId:" + u
		assert.Equal(t, b64sha1(body), req.Header.Get("X-Ops-Content-Hash"))
		assert.Equal(t, "algorithm=sha1;version="+version+";", req.Header.Get("X-Ops-Sign"))
		require.NoError(t, rsa.VerifyPKCS1v15(pub, crypto.Hash(0), []byte(canonical), sig))
	case "1.3":
		canonical = "Method:" + req.Method + "\nPath:" + path + "\nX-Ops-Content-Hash:" + b64sha256(body) +
			"\nX-Ops-Sign:version=1.3\nX-Ops-Timestamp:" + ts + "\nX-Ops-UserId:" + user +
			"\nX-Ops-Server-API-Version:" + fmt.Sprint(apiVersion)
		assert.Equal(t, b64sha256(body), req.Header.Get("X-Ops-Content-Hash"))
		assert.Equal(t, "algorithm=sha256;version=1.3;", req.Header.Get("X-Ops-Sign"))
		digest := sha256.Sum256([]byte(canonical))
		require.NoError(t, rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig))
	}
	assert.Equal(t, fmt.Sprint(apiVersion), req.Header.Get("X-Ops-Server-Api-Version"))
	// Blocks are 60 characters, except the last one
	for i := 1; req.Header.Get(fmt.Sprintf("X-Ops-Authorization-%d", i)) != ""; i++ {
		l := len(req.Header.Get(fmt.Sprintf("X-Ops-Authorization-%d", i)))
		if req.Header.Get(fmt.Sprintf("X-Ops-Authorization-%d", i+1)) != "" {
			assert.Equal(t, 60, l)
		} else {
			assert.LessOrEqual(t, l, 60)
		}
	}
}

func TestSigner_RoundTrip(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	pems := map[string][]byte{
		"pkcs1": pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}),
		"pkcs8": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}),
	}
	for kind, pemBytes := range pems {
		for _, version := range []string{"1.0", "1.1", "1.3"} {
			for _, api := range []int{0, 1, 2} {
				for _, body := range []string{"", `{"name":"node-1"}`, strings.Repeat("x", 200000)} {
					t.Run(fmt.Sprintf("%s/%s/api%d/body%d", kind, version, api, len(body)), func(t *testing.T) {
						s, err := newRequestSigner(pemBytes, "node-1", version, api)
						require.NoError(t, err)
						var rdr *bytes.Reader
						var req *http.Request
						if body == "" {
							req, err = http.NewRequestWithContext(context.Background(), "GET", "https://chef.example.com/organizations/o/nodes/node-1?x=1", nil)
						} else {
							rdr = bytes.NewReader([]byte(body))
							req, err = http.NewRequestWithContext(context.Background(), "PUT", "https://chef.example.com/organizations/o/nodes/node-1?x=1", rdr)
						}
						require.NoError(t, err)
						require.NoError(t, s.sign(req, "19.4.46"))
						verifyRequest(t, &key.PublicKey, req, body, version, api)
						if rdr != nil {
							// the body must still be sendable after signing
							got := new(bytes.Buffer)
							_, _ = got.ReadFrom(req.Body)
							assert.Equal(t, body, got.String())
						}
					})
				}
			}
		}
	}
}

func TestSigner_StaticHeaders(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	s, err := newRequestSigner(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), "n", "1.1", 2)
	require.NoError(t, err)
	req, _ := http.NewRequestWithContext(context.Background(), "GET", "https://h/organizations/o/nodes", nil)
	require.NoError(t, s.sign(req, "19.4.46"))
	assert.Equal(t, "application/json", req.Header.Get("Accept"))
	assert.Equal(t, "19.4.46", req.Header.Get("X-Chef-Version"))
	assert.True(t, strings.HasPrefix(req.Header.Get("User-Agent"), "Chef Client/19.4.46 (ruby-"), req.Header.Get("User-Agent"))
	assert.Empty(t, req.Header.Get("X-Ops-Request-Source"))
	// a different chef_version rebuilds the cached static set
	req2, _ := http.NewRequestWithContext(context.Background(), "GET", "https://h/organizations/o/nodes", nil)
	require.NoError(t, s.sign(req2, "18.0.0"))
	assert.Equal(t, "18.0.0", req2.Header.Get("X-Chef-Version"))
	assert.Contains(t, req2.Header.Get("User-Agent"), "Chef Client/18.0.0 ")
}

func TestSigner_BodyNotReplayable(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	s, err := newRequestSigner(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), "n", "1.1", 2)
	require.NoError(t, err)
	req, _ := http.NewRequestWithContext(context.Background(), "POST", "https://h/x", strings.NewReader("abc"))
	req.GetBody = nil
	assert.ErrorContains(t, s.sign(req, "1"), "not replayable")
}

func TestCanonicalPath(t *testing.T) {
	// mixlib-authentication canonical_path + chef_authn:canonical_path
	for in, want := range map[string]string{
		"/organizations/clownco":         "/organizations/clownco",
		"/organizations/clownco/":        "/organizations/clownco",
		"//organizations///clownco//":    "/organizations/clownco",
		"/":                              "/",
		"/organizations/o/nodes/node-1/": "/organizations/o/nodes/node-1",
	} {
		assert.Equal(t, want, canonicalPath(in), in)
	}
}

func TestNewRequestSigner_Validation(t *testing.T) {
	_, err := newRequestSigner([]byte("not pem"), "n", "1.1", 2)
	assert.ErrorContains(t, err, "no PEM data")
	_, err = newRequestSigner(nil, "n", "1.2", 2)
	assert.ErrorContains(t, err, "auth_protocol_version")
	_, err = newRequestSigner(nil, "n", "1.1", 3)
	assert.ErrorContains(t, err, "server_api_version")
}

func TestConfig_ClientProtocolDefaultsAndValidation(t *testing.T) {
	cfg := Default()
	assert.Equal(t, "1.1", cfg.AuthProtocolVersion)
	assert.Equal(t, 2, cfg.ServerAPIVersion)
	assert.Equal(t, "19.4.46", cfg.ChefVersion)
	assert.NoError(t, cfg.ValidateClientProtocol())
	for _, v := range []string{"1.0", "1.1", "1.3"} {
		cfg.AuthProtocolVersion = v
		assert.NoError(t, cfg.ValidateClientProtocol(), v)
	}
	for _, v := range []string{"", "1.2", "2.0", "1"} {
		cfg.AuthProtocolVersion = v
		assert.ErrorContains(t, cfg.ValidateClientProtocol(), "invalid auth_protocol_version", v)
	}
	cfg.AuthProtocolVersion = "1.1"
	for _, v := range []int{-1, 3} {
		cfg.ServerAPIVersion = v
		assert.ErrorContains(t, cfg.ValidateClientProtocol(), "invalid server_api_version")
	}
	for _, v := range []int{0, 1, 2} {
		cfg.ServerAPIVersion = v
		assert.NoError(t, cfg.ValidateClientProtocol())
	}
}

func TestSampleConfigDocumentsClientProtocol(t *testing.T) {
	old := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w
	PrintSampleConfig()
	os.Stdout = old
	require.NoError(t, w.Close())
	var buf bytes.Buffer
	_, err = buf.ReadFrom(r)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "# auth_protocol_version = \"1.1\"")
	assert.Contains(t, buf.String(), "# server_api_version = 2")
	assert.NotContains(t, buf.String(), "13.2.20")
}

func TestNewClientBody(t *testing.T) {
	cfg := Default()
	cfg.ServerAPIVersion = 0
	assert.Equal(t, map[string]interface{}{"name": "n", "validator": false, "admin": false}, newClientBody(&cfg, "n"))
	for _, v := range []int{1, 2} {
		cfg.ServerAPIVersion = v
		assert.Equal(t, map[string]interface{}{"name": "n", "validator": false}, newClientBody(&cfg, "n"))
	}
}

func TestNewRequestID(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id := newRequestID()
		assert.Regexp(t, re, id)
		seen[id] = true
	}
	assert.Len(t, seen, 100)
}

// --- apiRequest through a fake server ---

func signedTestServer(t *testing.T, handler http.HandlerFunc) (*Config, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	cfg := Default()
	cfg.ChefServerURL = srv.URL + "/organizations/test/"
	cfg.ClientName = "admin"
	cfg.ClientKey = writeTestKey(t, t.TempDir())
	return &cfg, srv
}

func TestAPIRequest_HeadersAndBody(t *testing.T) {
	var mu sync.Mutex
	var got *http.Request
	var gotBody string
	cfg, _ := signedTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(r.Body)
		mu.Lock()
		got, gotBody = r, b.String()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"x"}`))
	})
	client, err := getAPIClient(cfg)
	require.NoError(t, err)

	requests := make(chan *request, 10)
	var out map[string]string
	_, err = apiRequest(client, "node-1", cfg.ChefVersion, "POST", "nodes", map[string]string{"name": "node-1"}, &out, nil, requests) //nolint:bodyclose
	require.NoError(t, err)
	assert.Equal(t, "x", out["name"])

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, "/organizations/test/nodes", got.URL.Path)
	assert.Equal(t, `{"name":"node-1"}`, gotBody)
	assert.Equal(t, "2", got.Header.Get("X-Ops-Server-Api-Version"))
	assert.Equal(t, "algorithm=sha1;version=1.1;", got.Header.Get("X-Ops-Sign"))
	assert.Equal(t, "19.4.46", got.Header.Get("X-Chef-Version"))
	assert.Equal(t, "admin", got.Header.Get("X-Ops-Userid"))
	assert.NotEmpty(t, got.Header.Get("X-Ops-Timestamp"))
	assert.NotEmpty(t, got.Header.Get("X-Ops-Content-Hash"))
	assert.NotEmpty(t, got.Header.Get("X-Ops-Authorization-1"))
	assert.Equal(t, "application/json", got.Header.Get("Accept"))
	assert.Equal(t, "application/json", got.Header.Get("Content-Type"))
	assert.NotEmpty(t, got.Header.Get("X-Remote-Request-Id"))
	assert.Contains(t, got.Header.Get("User-Agent"), "Chef Client/19.4.46 (")
	_, hasSource := got.Header["X-Ops-Request-Source"]
	assert.False(t, hasSource, "X-Ops-Request-Source must not be sent")
}

func TestAPIRequest_ConfiguredVersions(t *testing.T) {
	var mu sync.Mutex
	var got http.Header
	cfg, _ := signedTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Clone()
		mu.Unlock()
	})
	cfg.AuthProtocolVersion = "1.3"
	cfg.ServerAPIVersion = 0
	client, err := getAPIClient(cfg)
	require.NoError(t, err)
	_, err = apiRequest(client, "n", cfg.ChefVersion, "GET", "nodes/n", nil, nil, nil, make(chan *request, 1)) //nolint:bodyclose
	require.NoError(t, err)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, "0", got.Get("X-Ops-Server-Api-Version"))
	assert.Equal(t, "algorithm=sha256;version=1.3;", got.Get("X-Ops-Sign"))
}

func TestGetAPIClient_RejectsBadProtocol(t *testing.T) {
	cfg, _ := signedTestServer(t, func(http.ResponseWriter, *http.Request) {})
	cfg.AuthProtocolVersion = "9.9"
	_, err := getAPIClient(cfg)
	assert.ErrorContains(t, err, "auth_protocol_version")
}

// --- cookbook manifests: segmented (API 0/1) and all_files (API 2) ---

func TestCookbookDownload_BothManifestShapes(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var srvURL string
	cfg, srv := signedTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	srvURL = srv.URL
	file := func(n string) string {
		return fmt.Sprintf(`{"name":%q,"path":%q,"checksum":"c","specificity":"default","url":%q}`, n, n, srvURL+"/bookshelf/"+n)
	}
	segmented := `{"c":{"name":"c-1.0.0","cookbook_name":"c","version":"1.0.0",
		"recipes":[` + file("recipes/default.rb") + `],"templates":[` + file("templates/a.erb") + `],"root_files":[` + file("metadata.rb") + `]}}`
	allFiles := `{"c":{"name":"c-1.0.0","cookbook_name":"c","version":"1.0.0",
		"all_files":[` + file("recipes/default.rb") + `,` + file("templates/a.erb") + `,` + file("metadata.rb") + `]}}`

	client, err := getAPIClient(cfg)
	require.NoError(t, err)
	for name, doc := range map[string]string{"segmented": segmented, "all_files": allFiles} {
		t.Run(name, func(t *testing.T) {
			var ckbks cookbooks
			require.NoError(t, json.Unmarshal([]byte(doc), &ckbks))
			require.Len(t, ckbks["c"].files(), 3)
			mu.Lock()
			paths = nil
			mu.Unlock()
			ckbks.download(&client, "n", "19.4.46", 1.0, make(chan *request, 10))
			mu.Lock()
			defer mu.Unlock()
			assert.ElementsMatch(t, []string{
				"/bookshelf/recipes/default.rb", "/bookshelf/templates/a.erb", "/bookshelf/metadata.rb",
			}, paths)
		})
	}
}

// --- benchmarks ---

func benchSignerKey(b *testing.B) []byte {
	b.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(b, err)
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
}

func BenchmarkSigner(b *testing.B) {
	pemBytes := benchSignerKey(b)
	body := []byte(`{"name":"node-1","chef_environment":"_default","run_list":["recipe[a]"]}`)
	for _, version := range []string{"1.0", "1.1", "1.3"} {
		b.Run(version, func(b *testing.B) {
			s, err := newRequestSigner(pemBytes, "node-1", version, 2)
			require.NoError(b, err)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				req, _ := http.NewRequestWithContext(context.Background(), "PUT", "https://chef.example.com/organizations/o/nodes/node-1", bytes.NewReader(body))
				if err := s.sign(req, "19.4.46"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkGoChefNewRequest is the previous request path (go-chef's own
// NewRequest, protocol 1.0, API version 1) for comparison with BenchmarkSigner.
func BenchmarkGoChefNewRequest(b *testing.B) {
	pemBytes := benchSignerKey(b)
	client, err := chef.NewClient(&chef.Config{Name: "node-1", Key: string(pemBytes), BaseURL: "https://chef.example.com/organizations/o/"})
	require.NoError(b, err)
	body := []byte(`{"name":"node-1","chef_environment":"_default","run_list":["recipe[a]"]}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req, err := client.NewRequest("PUT", "nodes/node-1", bytes.NewReader(body))
		if err != nil {
			b.Fatal(err)
		}
		req.Header.Set("X-Ops-Server-Api-Version", "1")
		req.Header.Set("X-Chef-Version", "13.2.20")
	}
}
