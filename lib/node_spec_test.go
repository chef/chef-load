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
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNodeName(t *testing.T) {
	assert.Equal(t, "chef-load-0", NodeName("chef-load", 0))
	assert.Equal(t, "a-b-99999", NodeName("a-b", 99999))
}

func TestResolveNodesFile(t *testing.T) {
	dir := t.TempDir()

	got, err := ResolveNodesFile("/explicit/path.jsonl", filepath.Join(dir, "chef-load.toml"), "p")
	require.NoError(t, err)
	assert.Equal(t, "/explicit/path.jsonl", got, "an explicit path wins")

	got, err = ResolveNodesFile("", filepath.Join(dir, "chef-load.toml"), "p")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "p-nodes.jsonl"), got, "defaults to the config file's directory")

	t.Chdir(dir)
	got, err = ResolveNodesFile("", "chef-load.toml", "p")
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(got), "a relative config path is made absolute")
	assert.Equal(t, "p-nodes.jsonl", filepath.Base(got))

	home := t.TempDir()
	t.Setenv("HOME", home)
	got, err = ResolveNodesFile("", "", "p")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "p-nodes.jsonl"), got, "falls back to the home directory")
}

func TestNewNodeSpec_Policyfile(t *testing.T) {
	cfg := Default()
	cfg.NodeNamePrefix = "n"
	cfg.LoadMode = "policyfile"
	cfg.PolicyGroup = "prod"
	cfg.Policyfiles = []string{"a", "b", "c"}
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		spec := newNodeSpec(&cfg, i)
		assert.Equal(t, NodeModePolicyfile, spec.Mode)
		assert.Equal(t, "prod", spec.PolicyGroup)
		seen[spec.PolicyName] = true
	}
	assert.Len(t, seen, 3, "policies are chosen from the whole pool")
}

func TestNewNodeSpec_MixedModeFraction(t *testing.T) {
	cfg := Default()
	cfg.NumNodes = 100
	cfg.LoadMode = "mixed"
	cfg.PolicyfilePercentage = 0.4
	cfg.PolicyName, cfg.PolicyGroup = "p", "g"
	policy := 0
	for i := 0; i < 100; i++ {
		if newNodeSpec(&cfg, i).UsesPolicyfile() {
			policy++
		}
	}
	assert.Equal(t, 40, policy)
}

func TestManifest_RoundTripAndDeduplicate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.jsonl")
	mw, err := openManifestWriter(path, ManifestHeader{NodeNamePrefix: "p", NumNodes: 3, CreatedAt: time.Now()}, nil, false)
	require.NoError(t, err)
	require.NoError(t, mw.Append(NodeSpec{Name: "p-1", Index: 1, Mode: NodeModeLegacy}))
	require.NoError(t, mw.Append(NodeSpec{Name: "p-0", Index: 0, Mode: NodeModePolicyfile, PolicyName: "x", PolicyGroup: "g"}))
	require.NoError(t, mw.Append(NodeSpec{Name: "p-1", Index: 1, Mode: NodeModeLegacy}))
	require.NoError(t, mw.Close())

	m, err := ReadManifest(path)
	require.NoError(t, err)
	require.Len(t, m.Nodes, 2)
	assert.Equal(t, "p-0", m.Nodes[0].Name, "sorted by index")
	assert.Equal(t, "x", m.Nodes[0].PolicyName)
}

func TestManifest_PartialTrailingLineIsDroppedAndTruncated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.jsonl")
	mw, err := openManifestWriter(path, ManifestHeader{NodeNamePrefix: "p"}, nil, false)
	require.NoError(t, err)
	require.NoError(t, mw.Append(NodeSpec{Name: "p-0", Index: 0, Mode: NodeModeLegacy}))
	require.NoError(t, mw.Close())

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	_, err = f.WriteString(`{"type":"node","name":"p-1","ind`) // interrupted write
	require.NoError(t, err)
	require.NoError(t, f.Close())

	m, err := ReadManifest(path)
	require.NoError(t, err)
	assert.Len(t, m.Nodes, 1)

	mw, err = openManifestWriter(path, ManifestHeader{}, m, false)
	require.NoError(t, err)
	require.NoError(t, mw.Append(NodeSpec{Name: "p-1", Index: 1, Mode: NodeModeLegacy}))
	require.NoError(t, mw.Close())

	m, err = ReadManifest(path)
	require.NoError(t, err)
	assert.Len(t, m.Nodes, 2, "the partial line was removed before appending")
}

func TestManifest_Errors(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
		return p
	}
	header := `{"type":"header","version":1,"node_name_prefix":"p"}` + "\n"

	_, err := ReadManifest(filepath.Join(dir, "missing"))
	assert.ErrorIs(t, err, os.ErrNotExist)

	_, err = ReadManifest(write("nohdr", `{"type":"node","name":"p-0"}`+"\n"))
	assert.ErrorContains(t, err, "before header")

	_, err = ReadManifest(write("empty", ""))
	assert.ErrorContains(t, err, "missing header")

	_, err = ReadManifest(write("badver", `{"type":"header","version":99}`+"\n"))
	assert.ErrorContains(t, err, "unsupported manifest version")

	_, err = ReadManifest(write("corrupt", header+"not json\n"+`{"type":"node","name":"p-0"}`+"\n"))
	assert.ErrorContains(t, err, "line 2")

	_, err = ReadManifest(write("dup", header+header))
	assert.ErrorContains(t, err, "duplicate header")
}

func TestBuildPrecreatedNode_Policyfile(t *testing.T) {
	cfg := Default()
	spec := NodeSpec{Name: "n-1", Mode: NodeModePolicyfile, PolicyName: "base", PolicyGroup: "prod"}
	node := buildPrecreatedNode(&cfg, spec, &PolicyDocument{RevisionID: "r", RunList: []string{"recipe[a::b]"}})
	assert.Equal(t, "base", node.PolicyName)
	assert.Equal(t, "prod", node.Environment)
	assert.Equal(t, []string{"recipe[a::b]"}, node.RunList)
	assert.Equal(t, "n-1", node.AutomaticAttributes["fqdn"])
	assert.Equal(t, []string{"a::b"}, node.AutomaticAttributes["recipes"])

	node = buildPrecreatedNode(&cfg, spec, nil)
	assert.Equal(t, "base", node.PolicyName, "a missing policy document must not break creation")
	assert.Nil(t, node.AutomaticAttributes["policy_revision"])
}

func TestStart_RejectsMissingOrEmptyNodesFile(t *testing.T) {
	cfg := Default()
	cfg.NodesFile = filepath.Join(t.TempDir(), "nope.jsonl")
	assert.ErrorContains(t, Start(&cfg), "cannot load nodes file")

	path := filepath.Join(t.TempDir(), "empty.jsonl")
	mw, err := openManifestWriter(path, ManifestHeader{NodeNamePrefix: "p"}, nil, false)
	require.NoError(t, err)
	require.NoError(t, mw.Close())
	cfg.NodesFile = path
	assert.ErrorContains(t, Start(&cfg), "contains no nodes")
}
