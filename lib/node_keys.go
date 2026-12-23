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
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/go-chef/chef"
	log "github.com/sirupsen/logrus"
)

// Per-node client identity (per_node_keys = true).
//
// Every simulated node owns an RSA-2048 key pair stored as
// <node_key_dir>/<node name>.pem (mode 0600). The public half is sent when the
// node's client is created and every later request of the node is signed with
// the private half, like a real chef-client.

const (
	nodeKeyBits    = 2048
	nodeKeyFileExt = ".pem"
	nodeKeyDirMode = 0o700
	nodeKeyMode    = 0o600
)

// keyGenSlots bounds the RSA generations running at once (CPU), however many
// callers (startup workers, precreate workers, replacement nodes) ask.
var keyGenSlots = make(chan struct{}, max(runtime.NumCPU(), 1))

// ResolveNodeKeyDir returns the directory holding the per-node keys. An
// explicit path wins. Otherwise it is <node_name_prefix>-node-keys next to the
// nodes file when one is set, else next to the config file (or in $HOME when
// no config file is in use), the same places the nodes file defaults to.
func ResolveNodeKeyDir(explicit, nodesFile, configFile, prefix string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	dir := ""
	switch {
	case nodesFile != "":
		abs, err := filepath.Abs(nodesFile)
		if err != nil {
			return "", fmt.Errorf("could not resolve nodes file path %s: %w", nodesFile, err)
		}
		dir = filepath.Dir(abs)
	case configFile != "":
		abs, err := filepath.Abs(configFile)
		if err != nil {
			return "", fmt.Errorf("could not resolve config file path %s: %w", configFile, err)
		}
		dir = filepath.Dir(abs)
	default:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("could not determine the default node_key_dir, set node_key_dir: %w", err)
		}
		dir = home
	}
	return filepath.Join(dir, prefix+"-node-keys"), nil
}

// ValidatePerNodeKeys checks the per_node_keys settings. It is a no-op when
// the mode is off. chef_server_creates_client_key conflicts with per_node_keys
// (the server would generate a second key the node never uses); per-node keys
// win and the setting is switched off with a warning.
func ValidatePerNodeKeys(config *Config) error {
	if !config.PerNodeKeys {
		return nil
	}
	if !config.RunChefClient || config.ChefServerURL == "" {
		return errors.New("per_node_keys requires chef_server_url (and client_name / client_key to create the node clients)")
	}
	if config.ClientName == "" || config.ClientKey == "" {
		return errors.New("per_node_keys requires client_name and client_key: they create the node clients")
	}
	if config.NodeKeyDir == "" {
		return errors.New("per_node_keys requires node_key_dir")
	}
	if config.ChefServerCreatesClientKey {
		log.Warn("per_node_keys overrides chef_server_creates_client_key: nodes send their own public key, the server does not generate one")
		config.ChefServerCreatesClientKey = false
	}
	return nil
}

// nodeKeyPath returns the key file of a node, refusing names that would
// escape the directory.
func nodeKeyPath(dir, nodeName string) (string, error) {
	if nodeName == "" || nodeName != filepath.Base(nodeName) || strings.ContainsAny(nodeName, `/\`) || nodeName == "." || nodeName == ".." {
		return "", fmt.Errorf("invalid node name %q for a key file", nodeName)
	}
	return filepath.Join(dir, nodeName+nodeKeyFileExt), nil
}

// loadNodeKey checks the key file of a node (mode, content) and returns its
// path. It never writes.
func loadNodeKey(dir, nodeName string) (string, error) {
	path, err := nodeKeyPath(dir, nodeName)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("no key for node %s: %w", nodeName, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("key file %s is not a regular file", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("key file %s has mode %04o, must not be accessible by group or others (chmod 600)", path, info.Mode().Perm())
	}
	if _, err := readNodePrivateKey(path); err != nil {
		return "", err
	}
	return path, nil
}

// ensureNodeKey returns the key file of a node, creating a new RSA key when
// there is none and create is true. An existing file is only reused if it
// passes loadNodeKey: a wrong mode or garbage content is an error and the file
// is never overwritten. created reports whether a key was generated.
func ensureNodeKey(dir, nodeName string, create bool) (path string, created bool, err error) {
	if path, err = loadNodeKey(dir, nodeName); err == nil {
		return path, false, nil
	}
	p, perr := nodeKeyPath(dir, nodeName)
	if perr != nil {
		return "", false, perr
	}
	if _, statErr := os.Lstat(p); statErr == nil || !errors.Is(statErr, os.ErrNotExist) {
		return "", false, err // exists but unusable, or unreadable: report why
	}
	if !create {
		return "", false, err
	}
	if err := os.MkdirAll(dir, nodeKeyDirMode); err != nil {
		return "", false, fmt.Errorf("cannot create node_key_dir %s: %w", dir, err)
	}
	keyGenSlots <- struct{}{}
	key, gerr := rsa.GenerateKey(rand.Reader, nodeKeyBits)
	<-keyGenSlots
	if gerr != nil {
		return "", false, fmt.Errorf("could not generate a key for node %s: %w", nodeName, gerr)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	tmp, err := os.CreateTemp(dir, ".key-*.tmp") // created 0600
	if err != nil {
		return "", false, fmt.Errorf("cannot write a key in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) //nolint:errcheck
	_, werr := tmp.Write(pemBytes)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return "", false, fmt.Errorf("cannot write the key of node %s: %w", nodeName, werr)
	}
	if err := os.Chmod(tmpName, nodeKeyMode); err != nil {
		return "", false, err
	}
	// Link, not rename: if another process created the key meanwhile, keep it.
	if lerr := os.Link(tmpName, p); lerr != nil {
		if errors.Is(lerr, os.ErrExist) {
			path, err = loadNodeKey(dir, nodeName)
			return path, false, err
		}
		if rerr := os.Rename(tmpName, p); rerr != nil { // file systems without hard links
			return "", false, fmt.Errorf("cannot store the key of node %s: %w", nodeName, rerr)
		}
	}
	return p, true, nil
}

// readNodePrivateKey parses an RSA private key file (PKCS#1 or PKCS#8 PEM).
func readNodePrivateKey(path string) (*rsa.PrivateKey, error) {
	raw, err := os.ReadFile(path) //nolint:gosec
	if err != nil {
		return nil, fmt.Errorf("could not read key file %s: %w", path, err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, fmt.Errorf("key file %s does not contain a PEM private key", path)
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if rk, ok := k.(*rsa.PrivateKey); ok {
			return rk, nil
		}
	}
	return nil, fmt.Errorf("key file %s is not a valid RSA private key", path)
}

// nodePublicKeyPEM returns the PEM public key (PKIX) of the key file, the form
// the Chef Server accepts in the public_key field of a client.
func nodePublicKeyPEM(path string) (string, error) {
	k, err := readNodePrivateKey(path)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}

// prepareNodeKeys makes sure every node has a usable key, using a bounded pool
// of workers that exit when the work is done. With create=false a missing key
// is an error. It returns the number of keys generated.
func prepareNodeKeys(dir string, names []string, create bool) (generated int, err error) {
	workers := min(max(runtime.NumCPU(), 1), max(len(names), 1))
	jobs := make(chan string)
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
		failures int
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for name := range jobs {
				_, made, kerr := ensureNodeKey(dir, name, create)
				mu.Lock()
				if kerr != nil {
					failures++
					if firstErr == nil {
						firstErr = kerr
					}
				}
				if made {
					generated++
				}
				mu.Unlock()
			}
		}()
	}
	for _, n := range names {
		jobs <- n
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return generated, fmt.Errorf("%d of %d node keys unusable in %s, first: %w", failures, len(names), dir, firstErr)
	}
	return generated, nil
}

// perNodeClients returns the API client a node signs with (its own name and
// key) and, when the node's client has to be created (create), the admin
// client that signs that creation plus the node's public key. A key is
// generated for a new node only when create is true.
func perNodeClients(config *Config, nodeName string, create bool) (nodeClient, adminClient chef.Client, publicKey string, err error) {
	keyPath, _, err := ensureNodeKey(config.NodeKeyDir, nodeName, create)
	if err != nil {
		return chef.Client{}, chef.Client{}, "", err
	}
	nodeClient, err = getSharedAPIClient(nodeName, keyPath, config.ChefServerURL, config.RequestTimeoutSeconds)
	if err != nil {
		return chef.Client{}, chef.Client{}, "", err
	}
	if !create {
		return nodeClient, chef.Client{}, "", nil
	}
	adminClient, err = getSharedAPIClient(config.ClientName, config.ClientKey, config.ChefServerURL, config.RequestTimeoutSeconds)
	if err != nil {
		return chef.Client{}, chef.Client{}, "", err
	}
	publicKey, err = nodePublicKeyPEM(keyPath)
	return nodeClient, adminClient, publicKey, err
}
