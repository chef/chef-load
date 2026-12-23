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
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	chef_load "github.com/chef/chef-load/v4/lib"
)

// The CLI tests re-run this test binary as chef-load: when CHEF_LOAD_RUN_MAIN is
// set, the binary runs Execute() with the arguments it was given instead of the
// tests. That exercises the real flag parsing, log.Fatal and os.Exit paths
// without building a separate binary.
func TestMain(m *testing.M) {
	if os.Getenv("CHEF_LOAD_RUN_MAIN") == "1" {
		Execute()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// setViper sets viper keys for one test and restores them afterwards. viper is
// global, so tests must not leak settings into each other.
func setViper(t *testing.T, kv map[string]interface{}) {
	t.Helper()
	old := map[string]interface{}{}
	for k, v := range kv {
		old[k] = viper.Get(k)
		viper.Set(k, v)
	}
	oldCfg := cfgFile
	t.Cleanup(func() {
		for k, v := range old {
			viper.Set(k, v)
		}
		cfgFile = oldCfg
	})
}

func TestConfigFromViper_RequiresAServer(t *testing.T) {
	setViper(t, map[string]interface{}{"chef_server_url": "", "data_collector_url": ""})
	_, err := configFromViper()
	assert.ErrorContains(t, err, "chef_server_url or data_collector_url")
}

func TestConfigFromViper_ChefServerNeedsCredentials(t *testing.T) {
	setViper(t, map[string]interface{}{
		"chef_server_url": "https://chef.example.com/organizations/o", "client_name": "", "client_key": "",
	})
	_, err := configFromViper()
	assert.ErrorContains(t, err, "client_name and client_key")
}

func TestConfigFromViper_ChefServer(t *testing.T) {
	setViper(t, map[string]interface{}{
		"chef_server_url": "https://chef.example.com/organizations/o", "client_name": "admin", "client_key": "/k.pem",
		"data_collector_url": "",
	})
	cfg, err := configFromViper()
	require.NoError(t, err)
	assert.True(t, cfg.RunChefClient)
	assert.Equal(t, "https://chef.example.com/organizations/o/", cfg.ChefServerURL, "a trailing slash is added")
	assert.Empty(t, cfg.NodesFile, "no nodes file unless one is asked for")
}

func TestConfigFromViper_DataCollectorOnly(t *testing.T) {
	setViper(t, map[string]interface{}{
		"chef_server_url": "", "data_collector_url": "https://automate.example.com/data-collector/v0/",
	})
	cfg, err := configFromViper()
	require.NoError(t, err)
	assert.False(t, cfg.RunChefClient)
	assert.NotEmpty(t, cfg.ChefServerURL, "data-collector-only mode still needs a placeholder server url")
}

func TestConfigFromViper_PrecreatedNodesDefaultsNextToConfigFile(t *testing.T) {
	dir := t.TempDir()
	setViper(t, map[string]interface{}{
		"chef_server_url": "https://chef.example.com/organizations/o", "client_name": "admin", "client_key": "/k.pem",
		"node_name_prefix": "fleet", "use_precreated_nodes": true, "nodes_file": "",
	})
	cfgFile = filepath.Join(dir, "chef-load.toml")

	cfg, err := configFromViper()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "fleet-nodes.jsonl"), cfg.NodesFile)
}

func TestConfigFromViper_ExplicitNodesFileWins(t *testing.T) {
	setViper(t, map[string]interface{}{
		"chef_server_url": "https://chef.example.com/organizations/o", "client_name": "admin", "client_key": "/k.pem",
		"use_precreated_nodes": true, "nodes_file": "/data/my-nodes.jsonl",
	})
	cfgFile = filepath.Join(t.TempDir(), "chef-load.toml")

	cfg, err := configFromViper()
	require.NoError(t, err)
	assert.Equal(t, "/data/my-nodes.jsonl", cfg.NodesFile)
}

func TestApplyNodesFileDefault(t *testing.T) {
	dir := t.TempDir()
	cfgFile = filepath.Join(dir, "sub", "chef-load.toml")
	t.Cleanup(func() { cfgFile = "" })

	cfg := chef_load.Default()
	cfg.NodeNamePrefix = "p"
	require.NoError(t, applyNodesFileDefault(&cfg))
	assert.Equal(t, filepath.Join(dir, "sub", "p-nodes.jsonl"), cfg.NodesFile)

	cfg.NodesFile = "/already/set.jsonl"
	require.NoError(t, applyNodesFileDefault(&cfg))
	assert.Equal(t, "/already/set.jsonl", cfg.NodesFile, "an existing value is never overwritten")
}

func TestCommandsAreRegistered(t *testing.T) {
	for _, name := range []string{"start", "generate", "precreate", "init", "version"} {
		cmd, _, err := rootCmd.Find([]string{name})
		require.NoError(t, err, name)
		assert.Equal(t, name, cmd.Name())
	}
}

func TestFlagsAndDefaults(t *testing.T) {
	root := rootCmd.PersistentFlags()
	for _, f := range []string{"config", "chef_server_url", "node_name_prefix", "num_nodes", "interval", "load_mode",
		"policy_name", "policy_group", "nodes_file", "use_precreated_nodes", "skip_client_creation"} {
		assert.NotNil(t, root.Lookup(f), "root flag %s", f)
	}
	assert.Equal(t, "false", root.Lookup("use_precreated_nodes").DefValue)
	assert.Equal(t, "", root.Lookup("nodes_file").DefValue)

	pre := precreateCmd.Flags()
	assert.Equal(t, "100", pre.Lookup("rate").DefValue, "default rate")
	assert.Equal(t, "50", pre.Lookup("concurrency").DefValue, "default concurrency")
	assert.Equal(t, "true", pre.Lookup("verify").DefValue, "verify defaults on")

	// The flags are bound to the config keys that chef_load.Config reads.
	assert.Equal(t, 100.0, viper.GetFloat64("precreate_rate"))
	assert.Equal(t, 50, viper.GetInt("precreate_concurrency"))
	assert.True(t, viper.GetBool("precreate_verify"))
}

func TestPrecreateRequiresAChefServer(t *testing.T) {
	setViper(t, map[string]interface{}{"chef_server_url": "", "data_collector_url": "https://a.example.com/data-collector/v0/"})
	err := precreateCmd.RunE(precreateCmd, nil)
	assert.ErrorContains(t, err, "chef_server_url is required")
}

func TestPrecreateRejectsBadConfig(t *testing.T) {
	setViper(t, map[string]interface{}{"chef_server_url": "", "data_collector_url": ""})
	err := precreateCmd.RunE(precreateCmd, nil)
	assert.ErrorContains(t, err, "chef_server_url or data_collector_url")
}

func TestConfigFromViper_PerNodeKeys(t *testing.T) {
	dir := t.TempDir()
	setViper(t, map[string]interface{}{
		"chef_server_url": "https://chef.example.com/organizations/o", "client_name": "admin", "client_key": "/k.pem",
		"node_name_prefix": "fleet", "per_node_keys": true, "node_key_dir": "",
		"chef_server_creates_client_key": true,
	})
	cfgFile = filepath.Join(dir, "chef-load.toml")
	cfg, err := configFromViper()
	require.NoError(t, err)
	assert.True(t, cfg.PerNodeKeys)
	assert.Equal(t, filepath.Join(dir, "fleet-node-keys"), cfg.NodeKeyDir)
	assert.False(t, cfg.ChefServerCreatesClientKey, "per_node_keys wins")

	setViper(t, map[string]interface{}{"per_node_keys": false, "node_key_dir": ""})
	cfg, err = configFromViper()
	require.NoError(t, err)
	assert.False(t, cfg.PerNodeKeys)
	assert.Empty(t, cfg.NodeKeyDir)
}
