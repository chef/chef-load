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

package commands

import (
	"errors"
	"fmt"
	"os"
	"strings"

	log "github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	chef_load "github.com/chef/chef-load/v4/lib"
)

var cfgFile string

var rootCmd = &cobra.Command{
	Use:   "chef-load",
	Short: "A tool for simulating loading chef data",
	Long: `A tool for simulating load on a Chef Server and/or a Chef Automate Server.
Complete documentation is available at https://github.com/chef/chef-load`,
	TraverseChildren: true,
	Run:              func(cmd *cobra.Command, args []string) {},
}

// Execute adds all child commands to the root command sets flags appropriately.
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}

func init() {
	cobra.OnInitialize(initConfig)
	rootCmd.PersistentFlags().StringVarP(&cfgFile, "config", "c", "", "config file (default is $HOME/.chef-load.toml)")
	rootCmd.PersistentFlags().StringP("data_collector_url", "d", "", "The data-collector url")
	// TODO: add the token flag for the data collector
	rootCmd.PersistentFlags().StringP("chef_server_url", "s", "", "The chef-server url")
	rootCmd.PersistentFlags().StringP("node_name_prefix", "p", "chef-load", "The nodes name prefix")
	rootCmd.PersistentFlags().IntP("num_nodes", "n", 0, "The number of nodes to simulate")
	rootCmd.PersistentFlags().IntP("num_actions", "a", 0, "The number of actions to generate")
	rootCmd.PersistentFlags().IntP("matrix.simulation.nodes", "N", 0, "The number of inspec nodes to generate")
	rootCmd.PersistentFlags().IntP("matrix.simulation.days", "D", 0, "The number of days worth of inspec nodes to generate")
	rootCmd.PersistentFlags().IntP("matrix.simulation.max_scans", "M", 0, "The number of max scans per day for inspec nodes to generate")
	rootCmd.PersistentFlags().IntP("matrix.simulation.total_max_scans", "T", 0, "The number of max scans per day for inspec nodes to generate")
	rootCmd.PersistentFlags().StringP("matrix.simulation.format", "F", "full", "Format of incoming inspec nodes to generate")
	rootCmd.PersistentFlags().BoolP("random_data", "r", false, "Generates random data")
	rootCmd.PersistentFlags().BoolP("liveness_agent", "l", false, "Generates liveness agent data")
	rootCmd.PersistentFlags().IntP("interval", "i", 30, "Interval between a node's chef-client runs, in minutes")
	// TODO unless these apply globally (they don't yet) they should be added to the "start" command.
	rootCmd.PersistentFlags().Float64P("download_cookbooks_scale_factor", "C", 1.0, "What probability (0.0 - 1.0) that any given cookbook will need to be downloaded")
	rootCmd.PersistentFlags().Int("download_threads", 1, "Cookbook files one run downloads concurrently (chef-client uses 10)")
	rootCmd.PersistentFlags().Int("max_concurrent_downloads", 0, "Cap on cookbook file downloads in flight across all runs (0 = unlimited)")
	rootCmd.PersistentFlags().BoolP("skip_client_creation", "S", false, "Skips creation of client during each node's initial chef-client run")
	rootCmd.PersistentFlags().Float64P("node_replacement_rate", "R", 0.0, "How frequently (0.0 - 1.0) are new nodes generated and old ones no longer run. Default 0.0")
	rootCmd.PersistentFlags().StringP("load_mode", "m", "policyfile", "Load mode: 'legacy' (recipes/roles/environments), 'policyfile', or 'mixed'")
	rootCmd.PersistentFlags().String("policy_name", "", "Policyfile policy name used when load_mode is 'policyfile' or 'mixed'")
	rootCmd.PersistentFlags().String("policy_group", "", "Policyfile policy group used when load_mode is 'policyfile' or 'mixed'")
	rootCmd.PersistentFlags().Float64("policyfile_percentage", 0.5, "Fraction (0.0-1.0) of nodes using policyfile when load_mode is 'mixed'")
	rootCmd.PersistentFlags().Bool("enable_compliance_phase", false, "Simulate the chef-client built-in compliance phase (sends inspec_report after each CCR)")
	rootCmd.PersistentFlags().Float64("compliance_phase_percentage", 1.0, "Fraction (0.0-1.0) of nodes that run the compliance phase when enable_compliance_phase is true")
	rootCmd.PersistentFlags().String("nodes_file", "", "Nodes file written by 'chef-load precreate' (default <node_name_prefix>-nodes.jsonl next to the config file)")
	rootCmd.PersistentFlags().Bool("use_precreated_nodes", false, "With 'start': run from the default nodes file created by 'chef-load precreate'")
	rootCmd.PersistentFlags().String("auth_protocol_version", chef_load.DefaultAuthProtocolVersion, "Request signing protocol version: 1.0, 1.1 or 1.3")
	rootCmd.PersistentFlags().Int("server_api_version", chef_load.DefaultServerAPIVersion, "X-Ops-Server-API-Version to send: 0, 1 or 2")
	rootCmd.PersistentFlags().Bool("per_node_keys", false, "Precreated nodes sign with their own client key, stored in the nodes file (which then holds private keys)")
	rootCmd.PersistentFlags().Int("per_node_keys_cache_size", chef_load.DefaultPerNodeKeysCacheSize, "With per_node_keys: number of parsed node keys 'start' keeps in memory")
	if err := viper.BindPFlags(rootCmd.PersistentFlags()); err != nil {
		log.WithField("error", err).Fatal("Failed to bind root flags")
	}
}

func initConfig() {
	if cfgFile != "" {
		// Use config file from the flag.
		viper.SetConfigFile(cfgFile)
		if err := viper.ReadInConfig(); err != nil {
			fmt.Println("Unable read config:", err)
			os.Exit(1)
		}
	} else {
		// TODO: @afiune if the user doesn't provide a config file
		// should we load it from the home directory or somewhere else
		// also, should we instead as them to run `chef-load init`?
		viper.SetConfigName(".chef-load")
		viper.SetConfigType("toml")
		viper.AddConfigPath("$HOME")
	}
}

func configFromViper() (*chef_load.Config, error) {
	cfg := chef_load.Default()
	if err := viper.Unmarshal(&cfg); err != nil {
		return nil, err
	}

	if err := cfg.ValidateClientProtocol(); err != nil {
		return nil, err
	}

	if cfg.ChefServerURL == "" && cfg.DataCollectorURL == "" {
		return nil, errors.New("you must set chef_server_url or data_collector_url or both")
	}

	if cfg.ChefServerURL != "" {
		cfg.RunChefClient = true
		if !strings.HasSuffix(cfg.ChefServerURL, "/") {
			cfg.ChefServerURL = cfg.ChefServerURL + "/"
		}
		if cfg.ClientName == "" || cfg.ClientKey == "" {
			return nil, errors.New("you must set client_name and client_key if chef_server_url is set")
		}
	}

	if cfg.UsePrecreatedNodes {
		if err := applyNodesFileDefault(&cfg); err != nil {
			return nil, err
		}
	}

	if cfg.DataCollectorURL != "" && cfg.ChefServerURL == "" {
		// make sure cfg.ChefServerURL is set to something because it is used
		// even when only in data-collector mode
		cfg.ChefServerURL = "https://chef.example.com/organizations/demo/"
	}

	return &cfg, nil
}

// applyNodesFileDefault sets the nodes file to <node_name_prefix>-nodes.jsonl
// next to the config file (or in $HOME without one) when no nodes file is set.
func applyNodesFileDefault(cfg *chef_load.Config) error {
	if cfg.NodesFile != "" {
		return nil
	}
	nodesFile, err := chef_load.ResolveNodesFile("", configFileInUse(), cfg.NodeNamePrefix)
	if err != nil {
		return err
	}
	cfg.NodesFile = nodesFile
	return nil
}

// configFileInUse returns the path of the config file chef-load is using, if any.
func configFileInUse() string {
	if cfgFile != "" {
		return cfgFile
	}
	return viper.ConfigFileUsed()
}
