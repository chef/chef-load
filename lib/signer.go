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
	"crypto"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // required by Chef signing protocols 1.0 and 1.1
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// This file implements Chef request signing ("mixlib-authentication") on our
// own because go-chef (v0.30.1) hard-codes X-Ops-Server-API-Version: 1 and
// only supports signing protocols 1.0 and 1.3.
//
// Verified against:
//   - mixlib-authentication 3.0.10, lib/mixlib/authentication/signedheaderauth.rb
//     (canonical request, header names, X-Ops-Sign "algorithm=..;version=..;",
//     60 character X-Ops-Authorization-N blocks) and digester.rb
//   - chef_authn src/chef_authn.erl + src/chef_authn.hrl (VERSION1_SIG_FORMAT,
//     VERSION1_3_SIG_FORMAT, the server side verifier) and its
//     test/chef_authn_tests.erl (golden vectors, see signer_test.go)
//   - chef lib/chef/http/authenticator.rb and chef-config config.rb
//     (authentication_protocol_version defaults to "1.1")

const (
	// DefaultAuthProtocolVersion is chef-client's default signing protocol
	// (chef-config config.rb authentication_protocol_version).
	DefaultAuthProtocolVersion = "1.1"
	// DefaultServerAPIVersion is the API version Chef Infra Client 19 negotiates.
	DefaultServerAPIVersion = 2

	authVersion10 = "1.0"
	authVersion11 = "1.1"
	authVersion13 = "1.3"

	// Signed requests are limited by the key size: PKCS#1 v1.5 for protocols
	// 1.0/1.1 signs the (about 180 byte) canonical request itself.
	maxAuthorizationHeaders = 40
	authorizationBlockSize  = 60
)

// ValidateClientProtocol checks auth_protocol_version and server_api_version.
func (c *Config) ValidateClientProtocol() error {
	switch c.AuthProtocolVersion {
	case authVersion10, authVersion11, authVersion13:
	default:
		return fmt.Errorf("invalid auth_protocol_version %q: must be one of \"1.0\", \"1.1\" or \"1.3\"", c.AuthProtocolVersion)
	}
	if c.ServerAPIVersion < 0 || c.ServerAPIVersion > 2 {
		return fmt.Errorf("invalid server_api_version %d: must be 0, 1 or 2", c.ServerAPIVersion)
	}
	return nil
}

// newClientBody is the body of POST /clients. Under API v1+ the Chef Server's
// client_spec (chef_client.erl) no longer lists "admin"; ej:valid ignores keys
// that are not in the spec so it would not be rejected, but the real client
// does not send it either.
func newClientBody(config *Config, name string) map[string]interface{} {
	body := map[string]interface{}{"name": name, "validator": false}
	if config.ServerAPIVersion < 1 {
		body["admin"] = false
	}
	return body
}

// requestSigner signs requests for one client name and key. It is safe for
// concurrent use; everything derived from the key and settings is computed once.
type requestSigner struct {
	key          *rsa.PrivateKey
	userID       string // plain client name, sent in X-Ops-UserId
	canonUserID  string // what goes into the canonical request (sha1 of userID for 1.1)
	version      string
	useSHA256    bool
	apiVersion   int
	apiVersionS  string
	signHeader   []string
	userIDHeader []string
	apiHeader    []string
	static       atomic.Pointer[staticHeaders]
	now          func() time.Time // overridden by tests
}

// staticHeaders are the headers that only depend on the chef version. The
// slices are shared between requests and must never be modified; net/http only
// reads request headers.
type staticHeaders struct {
	chefVersion string
	h           http.Header
}

var authHeaderNames = func() []string {
	n := make([]string, maxAuthorizationHeaders)
	for i := range n {
		n[i] = "X-Ops-Authorization-" + strconv.Itoa(i+1)
	}
	return n
}()

func parsePrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("no PEM data found in private key")
	}
	return parseDERPrivateKey(block.Bytes)
}

// parseDERPrivateKey parses a PKCS#1 or PKCS#8 RSA private key.
func parseDERPrivateKey(der []byte) (*rsa.PrivateKey, error) {
	if k, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return k, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("could not parse private key: %w", err)
	}
	k, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not an RSA key")
	}
	return k, nil
}

func newRequestSigner(pemBytes []byte, userID, authVersion string, apiVersion int) (*requestSigner, error) {
	cfg := Config{AuthProtocolVersion: authVersion, ServerAPIVersion: apiVersion}
	if err := cfg.ValidateClientProtocol(); err != nil {
		return nil, err
	}
	key, err := parsePrivateKey(pemBytes)
	if err != nil {
		return nil, err
	}
	return newRequestSignerForKey(key, userID, authVersion, apiVersion)
}

func newRequestSignerForKey(key *rsa.PrivateKey, userID, authVersion string, apiVersion int) (*requestSigner, error) {
	cfg := Config{AuthProtocolVersion: authVersion, ServerAPIVersion: apiVersion}
	if err := cfg.ValidateClientProtocol(); err != nil {
		return nil, err
	}
	s := &requestSigner{
		key:         key,
		userID:      userID,
		canonUserID: userID,
		version:     authVersion,
		useSHA256:   authVersion == authVersion13,
		apiVersion:  apiVersion,
		apiVersionS: strconv.Itoa(apiVersion),
		now:         time.Now,
	}
	if authVersion == authVersion11 {
		// signedheaderauth.rb: canonical_user_id = hashed user id for 1.1
		s.canonUserID = b64Digest(sha1.New(), []byte(userID)) //nolint:gosec
	}
	alg := "sha1"
	if s.useSHA256 {
		alg = "sha256"
	}
	// signedheaderauth.rb: "algorithm=#{algorithm};version=#{version};"
	s.signHeader = []string{"algorithm=" + alg + ";version=" + authVersion + ";"}
	s.userIDHeader = []string{userID}
	s.apiHeader = []string{s.apiVersionS}
	return s, nil
}

func b64Digest(h hash.Hash, data []byte) string {
	h.Write(data)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

var (
	sha1Pool   = sync.Pool{New: func() any { return sha1.New() }} //nolint:gosec
	sha256Pool = sync.Pool{New: func() any { return sha256.New() }}
	bufPool    = sync.Pool{New: func() any { b := make([]byte, 0, 1024); return &b }}
)

// userAgent is a fixed placeholder shaped like chef http_request.rb UA_COMMON:
// "Chef Client/<ver> (ruby-<v>-p<patch>; ohai-<v>; <platform>; +https://chef.io)".
func userAgent(chefVersion string) string {
	return "Chef Client/" + chefVersion + " (ruby-3.4.9-p100; ohai-19.1.0; x86_64-linux; +https://chef.io)"
}

func (s *requestSigner) staticFor(chefVersion string) http.Header {
	if st := s.static.Load(); st != nil && st.chefVersion == chefVersion {
		return st.h
	}
	h := http.Header{
		"Accept":                   {"application/json"},
		"User-Agent":               {userAgent(chefVersion)},
		"X-Chef-Version":           {chefVersion},
		"X-Ops-Server-Api-Version": s.apiHeader,
		"X-Ops-Sign":               s.signHeader,
		"X-Ops-Userid":             s.userIDHeader,
	}
	s.static.Store(&staticHeaders{chefVersion: chefVersion, h: h})
	return h
}

// canonicalPath mirrors signedheaderauth.rb canonical_path: query removed,
// repeated slashes collapsed, trailing slash dropped (chef_authn:canonical_path
// does the same). It only allocates when the path needs changes.
func canonicalPath(p string) string {
	clean := true
	for i := 0; i < len(p); i++ {
		if p[i] == '/' && i+1 < len(p) && p[i+1] == '/' {
			clean = false
			break
		}
	}
	if clean && (len(p) <= 1 || p[len(p)-1] != '/') {
		return p
	}
	var b strings.Builder
	b.Grow(len(p))
	for i := 0; i < len(p); i++ {
		if p[i] == '/' && i > 0 && p[i-1] == '/' {
			continue
		}
		b.WriteByte(p[i])
	}
	out := b.String()
	if len(out) > 1 && out[len(out)-1] == '/' {
		out = out[:len(out)-1]
	}
	return out
}

func appendB64(dst []byte, src []byte) []byte {
	n := base64.StdEncoding.EncodedLen(len(src))
	l := len(dst)
	dst = append(dst, make([]byte, n)...)
	base64.StdEncoding.Encode(dst[l:], src)
	return dst
}

// hashBody streams the request body through h (no buffering) using GetBody,
// so the body stays replayable for the actual send.
func hashBody(h hash.Hash, req *http.Request) error {
	if req.Body == nil || req.Body == http.NoBody {
		return nil
	}
	if req.GetBody == nil {
		return errors.New("request body is not replayable (GetBody is nil), cannot sign")
	}
	r, err := req.GetBody()
	if err != nil {
		return err
	}
	defer r.Close()
	_, err = io.Copy(h, r)
	return err
}

// sign sets every authentication and static header on req. The body must be
// replayable (http.NewRequest with a *bytes.Reader/Buffer/strings.Reader).
func (s *requestSigner) sign(req *http.Request, chefVersion string) error {
	h := req.Header
	for k, v := range s.staticFor(chefVersion) {
		h[k] = v
	}

	var hasher hash.Hash
	if s.useSHA256 {
		hasher = sha256Pool.Get().(hash.Hash)
		defer sha256Pool.Put(hasher)
	} else {
		hasher = sha1Pool.Get().(hash.Hash)
		defer sha1Pool.Put(hasher)
	}
	hasher.Reset()
	if err := hashBody(hasher, req); err != nil {
		return fmt.Errorf("could not hash request body: %w", err)
	}
	var sum [sha256.Size]byte
	bodyHash := hasher.Sum(sum[:0])

	bp := bufPool.Get().(*[]byte)
	defer bufPool.Put(bp)
	buf := (*bp)[:0]

	var b64Body [64]byte
	contentHash := string(appendB64(b64Body[:0], bodyHash))
	h["X-Ops-Content-Hash"] = []string{contentHash}

	var tsBuf [32]byte
	timestamp := string(s.now().UTC().AppendFormat(tsBuf[:0], "2006-01-02T15:04:05Z"))
	h["X-Ops-Timestamp"] = []string{timestamp}

	path := canonicalPath(req.URL.EscapedPath())
	if path == "" {
		path = "/"
	}

	buf = append(buf, "Method:"...)
	buf = append(buf, req.Method...)
	buf = append(buf, '\n')
	if s.useSHA256 {
		// signedheaderauth.rb / chef_authn VERSION1_3_SIG_FORMAT
		buf = append(buf, "Path:"...)
		buf = append(buf, path...)
		buf = append(buf, "\nX-Ops-Content-Hash:"...)
		buf = append(buf, contentHash...)
		buf = append(buf, "\nX-Ops-Sign:version=1.3\nX-Ops-Timestamp:"...)
		buf = append(buf, timestamp...)
		buf = append(buf, "\nX-Ops-UserId:"...)
		buf = append(buf, s.canonUserID...)
		buf = append(buf, "\nX-Ops-Server-API-Version:"...)
		buf = append(buf, s.apiVersionS...)
	} else {
		// VERSION1_SIG_FORMAT: hashed path is base64(sha1(path))
		hasher.Reset()
		hasher.Write([]byte(path))
		var pathSum [sha256.Size]byte
		var b64Path [64]byte
		hashedPath := appendB64(b64Path[:0], hasher.Sum(pathSum[:0]))
		buf = append(buf, "Hashed Path:"...)
		buf = append(buf, hashedPath...)
		buf = append(buf, "\nX-Ops-Content-Hash:"...)
		buf = append(buf, contentHash...)
		buf = append(buf, "\nX-Ops-Timestamp:"...)
		buf = append(buf, timestamp...)
		buf = append(buf, "\nX-Ops-UserId:"...)
		buf = append(buf, s.canonUserID...)
	}

	var sig []byte
	var err error
	if s.useSHA256 {
		hasher.Reset()
		hasher.Write(buf)
		sig, err = rsa.SignPKCS1v15(nil, s.key, crypto.SHA256, hasher.Sum(sum[:0]))
	} else {
		// Protocols 1.0/1.1 sign the canonical request itself with PKCS#1 v1.5
		// private-key encryption and no digest (mixlib: private_encrypt).
		sig, err = rsa.SignPKCS1v15(nil, s.key, crypto.Hash(0), buf)
	}
	if err != nil {
		return fmt.Errorf("could not sign request: %w", err)
	}

	// One string holds all blocks; the headers are substrings of it.
	enc := base64.StdEncoding.EncodeToString(sig)
	for i, n := 0, 0; i < len(enc); i, n = i+authorizationBlockSize, n+1 {
		end := min(i+authorizationBlockSize, len(enc))
		if n >= maxAuthorizationHeaders {
			return errors.New("signature too long")
		}
		h[authHeaderNames[n]] = []string{enc[i:end]}
	}
	*bp = buf[:0]
	return nil
}

// signingTransport carries the signer next to the single shared
// http.Transport, so apiRequest can find it from a chef.Client.
type signingTransport struct {
	*http.Transport
	signer *requestSigner
}

// newRequestID returns a random UUIDv4 for X-Remote-Request-Id. It uses
// crypto/rand (via google/uuid); that costs about a microsecond, negligible
// next to the RSA signature (~0.8 ms) on every request.
func newRequestID() string {
	return uuid.NewString()
}
