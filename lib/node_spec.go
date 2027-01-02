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
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// ManifestVersion is the version of the nodes file (manifest) format.
	// Version 2 added the optional per-node private_key; version 1 files
	// (no keys) are still read.
	ManifestVersion    = 2
	minManifestVersion = 1

	recordTypeHeader = "header"
	recordTypeNode   = "node"

	// NodeModePolicyfile and NodeModeLegacy describe which chef-client API
	// flow a pre-created node follows.
	NodeModePolicyfile = "policyfile"
	NodeModeLegacy     = "legacy"
)

// NodeName returns the name of the node at the given zero-based index.
// Every chef-load command (start, generate, precreate) derives node names with
// this function so the same prefix always addresses the same set of nodes.
func NodeName(prefix string, index int) string {
	return prefix + "-" + strconv.Itoa(index)
}

// NodeSpec is the identity of a single pre-created node. It is stored as one
// line in the nodes file, so that later `chef-load start` runs reuse exactly
// the same policy / run_list assignment the node was created with.
type NodeSpec struct {
	Type        string   `json:"type"`
	Name        string   `json:"name"`
	Index       int      `json:"index"`
	Mode        string   `json:"mode"`
	PolicyName  string   `json:"policy_name,omitempty"`
	PolicyGroup string   `json:"policy_group,omitempty"`
	RunList     []string `json:"run_list,omitempty"`
	Environment string   `json:"environment,omitempty"`
	// PrivateKey is the node's client key, base64 of the PKCS#1 or PKCS#8
	// DER. It is only set while writing a record: ReadManifest never keeps
	// it in memory (see keyAt/keyLen) so 100k nodes do not cost 160 MB.
	PrivateKey string `json:"private_key,omitempty"`

	// keyAt and keyLen locate this node's record (with its key) in the nodes
	// file. keyLen is 0 when the node has no key.
	keyAt  int64
	keyLen int
}

// HasKey reports whether the nodes file holds a private key for the node.
func (n NodeSpec) HasKey() bool {
	return n.keyLen > 0 || n.PrivateKey != ""
}

// UsesPolicyfile reports whether the node follows the policyfile API flow.
func (n NodeSpec) UsesPolicyfile() bool {
	return n.Mode == NodeModePolicyfile
}

// ManifestHeader is the first line of a nodes file. It records what the file
// was generated for so that later runs can detect a mismatched configuration.
type ManifestHeader struct {
	Type           string    `json:"type"`
	Version        int       `json:"version"`
	NodeNamePrefix string    `json:"node_name_prefix"`
	NumNodes       int       `json:"num_nodes"`
	LoadMode       string    `json:"load_mode"`
	PolicyGroup    string    `json:"policy_group,omitempty"`
	ChefServerURL  string    `json:"chef_server_url"`
	CreatedAt      time.Time `json:"created_at"`
}

// Manifest is the parsed content of a nodes file.
type Manifest struct {
	Header ManifestHeader
	// Nodes is sorted by index.
	Nodes []NodeSpec

	// validSize is the size in bytes of the leading part of the file that
	// consists of complete, valid lines. Anything after it is a partial line
	// left behind by an interrupted run.
	validSize int64
}

// ResolveNodesFile returns the nodes file path to use. An explicit path wins.
// Otherwise the file is placed next to the chef-load config file (or in the
// user's home directory, where chef-load looks for its default config file,
// when no config file is in use).
func ResolveNodesFile(explicit, configFile, prefix string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	dir := ""
	if configFile != "" {
		abs, err := filepath.Abs(configFile)
		if err != nil {
			return "", fmt.Errorf("could not resolve config file path %s: %w", configFile, err)
		}
		dir = filepath.Dir(abs)
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("could not determine the default nodes file location, set nodes_file: %w", err)
		}
		dir = home
	}
	return filepath.Join(dir, prefix+"-nodes.jsonl"), nil
}

// newNodeSpec decides the identity of the node at index. The same selection
// rules as a live chef-client run apply: in "mixed" mode the first
// policyfile_percentage of the node slots use the policyfile flow, and a
// random policy / run list is picked from the configured pools.
func newNodeSpec(config *Config, index int) NodeSpec {
	spec := NodeSpec{
		Type:  recordTypeNode,
		Name:  NodeName(config.NodeNamePrefix, index),
		Index: index,
		Mode:  NodeModeLegacy,
	}

	usePolicyfile := false
	switch config.LoadMode {
	case "policyfile":
		usePolicyfile = true
	case "mixed":
		usePolicyfile = config.NumNodes > 0 && float64(index)/float64(config.NumNodes) < config.PolicyfilePercentage
	}

	if usePolicyfile {
		spec.Mode = NodeModePolicyfile
		spec.PolicyGroup = config.PolicyGroup
		spec.PolicyName = config.PolicyName
		if len(config.Policyfiles) > 0 {
			spec.PolicyName = config.Policyfiles[rand.Intn(len(config.Policyfiles))] //nolint:gosec
		}
		return spec
	}

	spec.Environment = config.ChefEnvironment
	runList := config.RunList
	if len(config.RunLists) > 0 {
		runList = config.RunLists[rand.Intn(len(config.RunLists))] //nolint:gosec
	}
	spec.RunList = append([]string{}, runList...)
	return spec
}

// ReadManifest parses a nodes file. A trailing partial line (from an
// interrupted run) is ignored; a malformed line anywhere else is an error.
func ReadManifest(path string) (*Manifest, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	m := &Manifest{}
	seen := map[string]int{}
	reader := bufio.NewReaderSize(f, 1<<20)
	var offset int64
	lineNo := 0
	haveHeader := false

	for {
		line, err := reader.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("reading %s: %w", path, err)
		}
		if errors.Is(err, io.EOF) {
			// No trailing newline: this is a partial line from an interrupted
			// write. It is dropped, and validSize lets the caller truncate it.
			break
		}
		lineNo++
		lineStart, rawLen := offset, len(line)
		offset += int64(rawLen)
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}

		var probe struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(line, &probe); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, lineNo, err)
		}
		switch probe.Type {
		case recordTypeHeader:
			if haveHeader {
				return nil, fmt.Errorf("%s line %d: duplicate header", path, lineNo)
			}
			if err := json.Unmarshal(line, &m.Header); err != nil {
				return nil, fmt.Errorf("%s line %d: %w", path, lineNo, err)
			}
			haveHeader = true
		case recordTypeNode:
			if !haveHeader {
				return nil, fmt.Errorf("%s line %d: node record before header", path, lineNo)
			}
			var spec NodeSpec
			if err := json.Unmarshal(line, &spec); err != nil {
				return nil, fmt.Errorf("%s line %d: %w", path, lineNo, err)
			}
			if spec.Name == "" {
				return nil, fmt.Errorf("%s line %d: node record has no name", path, lineNo)
			}
			if spec.PrivateKey != "" {
				spec.PrivateKey, spec.keyAt, spec.keyLen = "", lineStart, rawLen
			}
			// The first record of a node wins, except that a later record with
			// a key replaces one without (a client that was deleted and
			// re-created by precreate).
			if i, dup := seen[spec.Name]; !dup {
				seen[spec.Name] = len(m.Nodes)
				m.Nodes = append(m.Nodes, spec)
			} else if spec.keyLen > 0 {
				m.Nodes[i] = spec
			}
		default:
			return nil, fmt.Errorf("%s line %d: unknown record type %q", path, lineNo, probe.Type)
		}
		m.validSize = offset
	}

	if !haveHeader {
		return nil, fmt.Errorf("%s: missing header line", path)
	}
	if m.Header.Version < minManifestVersion || m.Header.Version > ManifestVersion {
		return nil, fmt.Errorf("%s: unsupported manifest version %d (supported: %d to %d)", path, m.Header.Version, minManifestVersion, ManifestVersion)
	}
	sort.SliceStable(m.Nodes, func(i, j int) bool { return m.Nodes[i].Index < m.Nodes[j].Index })
	return m, nil
}

// manifestWriter appends records to a nodes file. It is safe for concurrent
// use. Records are buffered and flushed every flushEvery records or
// flushInterval, and on Close, so an interrupted run loses almost nothing.
type manifestWriter struct {
	mu            sync.Mutex
	f             *os.File
	w             *bufio.Writer
	pending       int
	lastFlush     time.Time
	flushEvery    int
	flushInterval time.Duration
}

// openManifestWriter opens path for appending. When the file does not exist (or
// is empty) the header is written first. When m is non-nil the file is first
// truncated to m.validSize to drop a partial trailing line.
// When private is true the file holds private keys and is restricted to its
// owner (mode 0600, also applied to an existing file).
func openManifestWriter(path string, header ManifestHeader, m *Manifest, private bool) (*manifestWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, fileMode(private)) //nolint:gosec
	if err != nil {
		return nil, err
	}
	if private {
		if err := f.Chmod(0o600); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	if m != nil {
		if err := f.Truncate(m.validSize); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		_ = f.Close()
		return nil, err
	}

	mw := &manifestWriter{
		f:             f,
		w:             bufio.NewWriterSize(f, 256<<10),
		lastFlush:     time.Now(),
		flushEvery:    100,
		flushInterval: time.Second,
	}
	if m == nil {
		header.Type = recordTypeHeader
		header.Version = ManifestVersion
		if err := mw.write(header); err != nil {
			_ = f.Close()
			return nil, err
		}
		if err := mw.flushLocked(); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	return mw, nil
}

func (mw *manifestWriter) write(v interface{}) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	_, err = mw.w.Write(line)
	return err
}

func (mw *manifestWriter) flushLocked() error {
	mw.pending = 0
	mw.lastFlush = time.Now()
	return mw.w.Flush()
}

// Append records a node as present on the server.
func (mw *manifestWriter) Append(spec NodeSpec) error {
	mw.mu.Lock()
	defer mw.mu.Unlock()
	spec.Type = recordTypeNode
	if err := mw.write(spec); err != nil {
		return err
	}
	mw.pending++
	if mw.pending >= mw.flushEvery || time.Since(mw.lastFlush) >= mw.flushInterval {
		return mw.flushLocked()
	}
	return nil
}

// Close flushes buffered records to disk and closes the file.
func (mw *manifestWriter) Close() error {
	mw.mu.Lock()
	defer mw.mu.Unlock()
	err := mw.flushLocked()
	if serr := mw.f.Sync(); err == nil {
		err = serr
	}
	if cerr := mw.f.Close(); err == nil {
		err = cerr
	}
	return err
}

// normalizeServerURL makes chef_server_url values comparable.
func normalizeServerURL(u string) string {
	return strings.TrimRight(strings.TrimSpace(u), "/")
}

// fileMode is the mode a new nodes file is created with.
func fileMode(private bool) os.FileMode {
	if private {
		return 0o600
	}
	return 0o644
}
