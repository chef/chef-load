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
	"container/list"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/go-chef/chef"
)

// DefaultPerNodeKeysCacheSize is the default per_node_keys_cache_size.
const DefaultPerNodeKeysCacheSize = 1024

// Per-node keys (per_node_keys = true) are stored in the nodes file as
// base64 of the key's DER encoding ("private_key"): about 1.6 KB for RSA-2048,
// a little smaller than the 1.7 KB PEM with its escaped newlines.
//
// Memory: ReadManifest does not keep the keys. It records where each node's
// line is in the file (NodeSpec.keyAt/keyLen), and nodeKeyStore re-reads and
// parses a key with one pread when a run starts, keeping only the most
// recently used parsed signers (an LRU of per_node_keys_cache_size). Memory
// therefore does not grow with the number of nodes.

// clientKeyResponse is the part of the POST /clients response that carries the
// generated key. API v0 returns private_key at the top level; API v1 and v2
// return it in chef_key (chef_wm_clients.erl finalize_create_body and
// oc_chef_wm_key_base.erl).
type clientKeyResponse struct {
	PrivateKey string `json:"private_key"`
	ChefKey    struct {
		PrivateKey string `json:"private_key"`
	} `json:"chef_key"`
}

// encodedKey returns the manifest encoding of the generated private key.
func (r *clientKeyResponse) encodedKey() (string, error) {
	p := r.ChefKey.PrivateKey
	if p == "" {
		p = r.PrivateKey
	}
	if p == "" {
		return "", errors.New("the server response contains no private key")
	}
	block, _ := pem.Decode([]byte(p))
	if block == nil {
		return "", errors.New("the private key in the server response is not PEM")
	}
	if _, err := parseDERPrivateKey(block.Bytes); err != nil {
		return "", err // never includes key material
	}
	return base64.StdEncoding.EncodeToString(block.Bytes), nil
}

// nodeKeyStore hands out request signers for pre-created nodes.
type nodeKeyStore struct {
	f           *os.File
	authVersion string
	apiVersion  int
	capacity    int

	mu  sync.Mutex
	lru *list.List // of *nodeKeyEntry, most recently used first
	idx map[string]*list.Element
}

type nodeKeyEntry struct {
	name   string
	signer *requestSigner
}

// openNodeKeyStore checks that every node in specs has a key and opens the
// nodes file for reading keys on demand.
func openNodeKeyStore(config *Config, specs []NodeSpec) (*nodeKeyStore, error) {
	var missing []string
	for _, s := range specs {
		if !s.HasKey() {
			missing = append(missing, s.Name)
		}
	}
	if len(missing) > 0 {
		first := missing
		if len(first) > 5 {
			first = first[:5]
		}
		return nil, fmt.Errorf("per_node_keys is enabled but %d of %d nodes in %s have no private key (for example %s). "+
			"Their clients already existed on the Chef Server when precreate ran, so the key is unknown. "+
			"Delete those clients (knife client delete) and run precreate again, or precreate with a new node_name_prefix",
			len(missing), len(specs), config.NodesFile, strings.Join(first, ", "))
	}
	f, err := os.Open(config.NodesFile)
	if err != nil {
		return nil, err
	}
	size := config.PerNodeKeysCacheSize
	if size < 1 {
		size = DefaultPerNodeKeysCacheSize
	}
	return &nodeKeyStore{
		f: f, authVersion: config.AuthProtocolVersion, apiVersion: config.ServerAPIVersion,
		capacity: size, lru: list.New(), idx: map[string]*list.Element{},
	}, nil
}

// signerFor returns the signer for spec, parsing its key on a cache miss.
func (s *nodeKeyStore) signerFor(spec *NodeSpec) (*requestSigner, error) {
	s.mu.Lock()
	if el, ok := s.idx[spec.Name]; ok {
		s.lru.MoveToFront(el)
		sg := el.Value.(*nodeKeyEntry).signer
		s.mu.Unlock()
		return sg, nil
	}
	s.mu.Unlock()

	// Miss: read and parse outside the lock (two runs of the same node cannot
	// overlap, so a duplicate parse is not a practical concern).
	sg, err := s.load(spec)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.idx[spec.Name]; ok {
		s.lru.MoveToFront(el)
		return el.Value.(*nodeKeyEntry).signer, nil
	}
	s.idx[spec.Name] = s.lru.PushFront(&nodeKeyEntry{name: spec.Name, signer: sg})
	for s.lru.Len() > s.capacity {
		last := s.lru.Back()
		s.lru.Remove(last)
		delete(s.idx, last.Value.(*nodeKeyEntry).name)
	}
	return sg, nil
}

func (s *nodeKeyStore) load(spec *NodeSpec) (*requestSigner, error) {
	line := make([]byte, spec.keyLen)
	if _, err := s.f.ReadAt(line, spec.keyAt); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("could not read the key of %s from the nodes file: %w", spec.Name, err)
	}
	var rec struct {
		Name       string `json:"name"`
		PrivateKey string `json:"private_key"`
	}
	if err := json.Unmarshal(line, &rec); err != nil || rec.Name != spec.Name {
		return nil, fmt.Errorf("the nodes file changed while chef-load was running (record of %s)", spec.Name)
	}
	der, err := base64.StdEncoding.DecodeString(rec.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("invalid private key for %s in the nodes file", spec.Name)
	}
	key, err := parseDERPrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("invalid private key for %s in the nodes file: %w", spec.Name, err)
	}
	return newRequestSignerForKey(key, spec.Name, s.authVersion, s.apiVersion)
}

// clientFor returns a copy of the shared client that signs as spec's node. It
// reuses the shared *http.Transport (and its connection pool); only the small
// signingTransport and http.Client wrappers are allocated per run. Every
// request of the run goes through the returned client, so all of them
// (cookbooks, roles, data-collector on the Chef Server, ...) use the node's identity.
func (s *nodeKeyStore) clientFor(shared chef.Client, spec *NodeSpec) (chef.Client, error) {
	sg, err := s.signerFor(spec)
	if err != nil {
		return chef.Client{}, err
	}
	return clientWithSigner(shared, sg)
}

// clientWithSigner copies the shared client so that it signs with sg.
func clientWithSigner(shared chef.Client, sg *requestSigner) (chef.Client, error) {
	st, ok := shared.Client.Transport.(*signingTransport)
	if !ok {
		return chef.Client{}, errors.New("API client was not created by getAPIClient")
	}
	c := shared
	c.Client = &http.Client{Transport: &signingTransport{Transport: st.Transport, signer: sg}}
	return c, nil
}

// openNodeKeyReader opens the nodes file for load() only (no cache).
func openNodeKeyReader(config *Config) (*nodeKeyStore, error) {
	f, err := os.Open(config.NodesFile)
	if err != nil {
		return nil, err
	}
	return &nodeKeyStore{f: f, authVersion: config.AuthProtocolVersion, apiVersion: config.ServerAPIVersion}, nil
}
