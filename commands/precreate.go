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
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	log "github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	chef_load "github.com/chef/chef-load/v4/lib"
)

var precreateCmd = &cobra.Command{
	Use:   "precreate",
	Short: "Pre-create clients and nodes on the Chef Server and record them in a nodes file",
	Long: `Creates num_nodes clients and nodes on the Chef Server at a controlled pace and
records them in a nodes file. Use the nodes file with "chef-load start" to simulate
chef-client runs from nodes that already exist, instead of creating new nodes on the fly.

The command can be interrupted and re-run: nodes that already exist are left untouched
and creation continues where it left off.`,
	SilenceUsage:     true,
	TraverseChildren: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		config, err := configFromViper()
		if err != nil {
			return err
		}
		if !config.RunChefClient {
			return errors.New("chef_server_url is required to pre-create nodes")
		}
		if err := applyNodesFileDefault(config); err != nil {
			return err
		}

		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()

		result, err := chef_load.Precreate(ctx, config)
		if result != nil {
			log.WithFields(log.Fields{
				"nodes":      result.Total,
				"created":    result.Created,
				"existed":    result.Existed,
				"failed":     result.Failed,
				"not_run":    result.Skipped,
				"elapsed":    result.Elapsed.Round(1e8).String(),
				"nodes_file": config.NodesFile,
			}).Info("Pre-create finished")
		}
		if err != nil {
			return err
		}
		if result.Failed > 0 || result.Skipped > 0 {
			return errors.New("not all nodes were created; run the same command again to continue")
		}
		return nil
	},
}

func init() {
	rootCmd.AddCommand(precreateCmd)
	precreateCmd.Flags().Float64("rate", 100, "Maximum nodes created per second (0 = unlimited). Reduced automatically when the server returns errors")
	precreateCmd.Flags().Int("concurrency", 50, "Maximum number of nodes being created at the same time")
	precreateCmd.Flags().Bool("verify", true, "Check the server for each client and node before creating it")
	if err := viper.BindPFlag("precreate_rate", precreateCmd.Flags().Lookup("rate")); err != nil {
		log.WithField("error", err).Fatal("Failed to bind precreate flag")
	}
	if err := viper.BindPFlag("precreate_concurrency", precreateCmd.Flags().Lookup("concurrency")); err != nil {
		log.WithField("error", err).Fatal("Failed to bind precreate flag")
	}
	if err := viper.BindPFlag("precreate_verify", precreateCmd.Flags().Lookup("verify")); err != nil {
		log.WithField("error", err).Fatal("Failed to bind precreate flag")
	}
}
