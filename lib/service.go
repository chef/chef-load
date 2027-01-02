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
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net/url"
	"os"
	"path"
	"time"

	log "github.com/sirupsen/logrus"
)

type UTCFormatter struct {
	log.Formatter
}

func (u UTCFormatter) Format(e *log.Entry) ([]byte, error) {
	e.Time = e.Time.UTC()
	return u.Formatter.Format(e)
}

type runner struct {
	NodeName string
	FirstRun bool
	// Spec is set for pre-created nodes and fixes the node's identity.
	Spec *NodeSpec
	// Keys supplies the node's own signing key when per_node_keys is on.
	Keys *nodeKeyStore
	// Cookbooks is the node's cookbook cache (download_cookbooks = "first"),
	// nil otherwise. A replaced node gets a new one; the old one is garbage.
	Cookbooks *cookbookCache
}

type request struct {
	Method     string `json:"method"`
	Url        string `json:"url"`
	StatusCode int    `json:"status_code"`
}

var logger = log.New()

const DateTimeFormat = "2006-01-02T15:04:05Z"

// setupRequestLogger directs the API request log to config.LogFile.
func setupRequestLogger(config *Config) {
	logger.Formatter = UTCFormatter{&log.JSONFormatter{}}
	logger.SetNoLock()

	if err := os.MkdirAll(path.Dir(config.LogFile), 0755); err != nil { //nolint:gosec
		log.WithField("error", err).Fatal("Failed to create directory")
	}
	file, err := os.OpenFile(config.LogFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644) //nolint:gosec
	if err == nil {
		logger.Out = file
	} else {
		log.WithField("error", err).Fatal("Failed to log to file")
	}
}

// Start runs the continuous load until it is interrupted. When
// config.NodesFile is set the nodes are taken from that pre-created nodes file.
func Start(config *Config) error {
	if err := validatePerNodeKeysForStart(config); err != nil {
		return err
	}
	var (
		requestAggregator = make(amountOfRequests)
		requests          = make(chan *request)
		specs             []NodeSpec
		keys              *nodeKeyStore
		err               error
	)

	if config.NodesFile != "" {
		var manifest *Manifest
		manifest, err = ReadManifest(config.NodesFile)
		if err != nil {
			return fmt.Errorf("cannot load nodes file: %w", err)
		}
		if len(manifest.Nodes) == 0 {
			return fmt.Errorf("nodes file %s contains no nodes; run `chef-load precreate` first", config.NodesFile)
		}
		if normalizeServerURL(manifest.Header.ChefServerURL) != normalizeServerURL(config.ChefServerURL) {
			log.WithFields(log.Fields{
				"nodes_file":      manifest.Header.ChefServerURL,
				"chef_server_url": config.ChefServerURL,
			}).Warn("The nodes file was created for a different chef_server_url")
		}
		specs = manifest.Nodes
		if config.PerNodeKeys {
			if keys, err = openNodeKeyStore(config, specs); err != nil {
				return err
			}
		}
		config.NumNodes = len(specs)
		config.NodeReplacementRate = 0
		config.SkipClientCreation = true
	}
	if config.NumNodes <= 0 {
		return fmt.Errorf("num_nodes must be greater than 0")
	}

	setupRequestLogger(config)

	log.WithFields(log.Fields{
		"nodes":               config.NumNodes,
		"actions":             config.NumActions,
		"interval":            config.Interval,
		"prefix":              config.NodeNamePrefix,
		"skip-create-clients": config.SkipClientCreation,
		"nodes_file":          config.NodesFile,
	}).Info("Starting chef-load")

	var (
		delayBetweenConverges = time.Duration(math.Ceil(float64(time.Duration(config.Interval)*(time.Minute/time.Nanosecond))/float64(config.NumNodes))) * time.Nanosecond

		// hardcode each node's liveness ping interval to 30 minutes
		delayBetweenLivenessAgentPing = time.Duration(math.Ceil(float64(time.Duration(30)*(time.Minute/time.Nanosecond))/float64(config.NumNodes))) * time.Nanosecond
	)

	log.Printf("Delay between converges = %s\n", delayBetweenConverges)
	var delayBetweenActions time.Duration
	if config.NumActions > 0 {
		delayBetweenActions = time.Duration(math.Ceil(float64(time.Duration(config.Interval)*(time.Minute/time.Nanosecond))/float64(config.NumActions))) * time.Nanosecond
	}

	var startTime = time.Now()

	// Scheduler statistics: one "Load stats" line in log_file every
	// loadStatsInterval, so a reader can tell whether the configured load
	// was delivered and, if not, whether runs waited for a free node slot
	// or the scheduler woke up late.
	stats := newLoadStats(startTime)
	go logLoadStats(stats, loadStatsInterval, config.NumNodes, float64(config.NumNodes)/float64(config.Interval), nil)
	// This goroutine aggregates API requests and handles and handles interrupt
	// to display a final report.
	go func() {
		sigs := make(chan os.Signal, 1)
		notifySignals(sigs)

		for {
			select {
			case req := <-requests:
				requestAggregator.addRequest(request{Method: req.Method, Url: req.Url, StatusCode: req.StatusCode})
			case sig := <-sigs:
				log.WithFields(log.Fields{"syscall": sig}).Info("Signal received")
				printAPIRequestProfile(startTime, requestAggregator)
				log.Info("Stopping chef-load")
				os.Exit(0)
			}
		}
	}()

	// Create initial group of runs at the scheduled interval
	var nodes = make([]runner, config.NumNodes)
	var nodeNameIdx = 0
	for i := 0; i < config.NumNodes; i++ {
		if specs != nil {
			nodes[i] = runner{NodeName: specs[i].Name, Spec: &specs[i], Keys: keys, Cookbooks: newCookbookCache(config)}
		} else {
			nodes[i] = runner{NodeName: NodeName(config.NodeNamePrefix, nodeNameIdx), FirstRun: true, Cookbooks: newCookbookCache(config)}
			nodeNameIdx++
		}
	}

	if config.LivenessAgent {
		// The liveness agent pings the initial set of node names.
		livenessNames := make([]string, len(nodes))
		for i, n := range nodes {
			livenessNames[i] = n.NodeName
		}
		go func() {
			dataCollectorClient, err := getDataCollectorClient(config, requests)
			if err != nil {
				log.WithField("error", err).Error("Liveness agent disabled")
				return
			}
			chefServerURL, err := url.ParseRequestURI(config.ChefServerURL)
			if err != nil {
				log.WithField("error", err).Error("Liveness agent disabled: invalid chef_server_url")
				return
			}

			// Never stop sending liveness ping
			for {
				for _, nodeName := range livenessNames {
					go func() {
						if _, err := livenessPing(nodeName, chefServerURL, dataCollectorClient); err != nil {
							log.WithField("error", err).Warn("livenessPing failed")
						}
					}()
					time.Sleep(delayBetweenLivenessAgentPing)
				}
			}
		}()
	}

	// The Actions goroutine
	if config.DataCollectorURL != "" && config.NumActions > 0 {
		go func() {
			dataCollectorClient, err := getDataCollectorClient(config, requests)
			if err != nil {
				log.WithField("error", err).Error("Actions disabled")
				return
			}

			// Never stop sending actions
			for {
				for i := 1; i <= config.NumActions; i++ {
					go func() {
						if _, err := chefAction(randomActionType(), dataCollectorClient); err != nil {
							log.WithField("error", err).Warn("chefAction failed")
						}
					}()
					time.Sleep(delayBetweenActions)
				}
			}
		}()
	}
	// Cleanup: split these sections into their own functions

	// The Nodes (CCRs) goroutine
	// var nodeNames = make([]string, config.NumNodes)
	var ccrCompletion = make(chan int, config.NumNodes)
	// var replaceNode = false
	for i := range nodes {
		ccrCompletion <- i // trigger the first run for node 'i'
	}

	var timeout = false
	// waitStart is when the scheduler started waiting for a free node slot:
	// the end of its last pacing sleep. A wait across several 100 ms busy
	// timeouts is counted once, in full, when a slot frees up.
	var waitStart time.Time
	//var lastRunStart = time.Now()
	for {
		if !timeout {
			before := time.Now()
			time.Sleep(delayBetweenConverges)
			waitStart = time.Now()
			stats.slept(delayBetweenConverges, waitStart.Sub(before))
		}
		select {
		case n := <-ccrCompletion:
			timeout = false
			stats.waitUntil(&waitStart, time.Now())
			if !config.SkipClientCreation && rand.Float64() < config.NodeReplacementRate { //nolint:gosec
				nodes[n] = runner{NodeName: NodeName(config.NodeNamePrefix, nodeNameIdx), FirstRun: true, Cookbooks: newCookbookCache(config)}
				nodeNameIdx++
			}
			// confirming that throttle effect ensures we have a maximum of NumNodes concurrent CCRs happening
			// log.Printf("[node %s] starting CCR. Elapsed since most recent CCR on any node: %s", nodes[n].NodeName, time.Since(lastRunStart))
			// lastRunStart = time.Now()
			// Count the run when it returns (not when its slot is handed back:
			// the slots pre-filled above are not completed runs). The runner
			// is copied here, before FirstRun is cleared below, exactly as
			// passing nodes[n] to the goroutine directly would.
			run := nodes[n]
			stats.dispatch()
			go func() {
				ChefClientRun(config, run, requests, ccrCompletion, uint32(n)) //nolint:gosec
				stats.runEnded()
			}()
			nodes[n].FirstRun = false
		case <-time.After(time.Millisecond * 100):
			fmt.Println("All clients busy, waiting for one to complete before next run. Server may be responding slowly")
			stats.busyTimeout()
			stats.waitUntil(&waitStart, time.Now()) // book the wait so far in the current period
			timeout = true
		}
	}
}

// validatePerNodeKeysForStart checks the settings per_node_keys depends on.
func validatePerNodeKeysForStart(config *Config) error {
	if !config.PerNodeKeys {
		return nil
	}
	switch {
	case config.NodesFile == "":
		return errors.New("per_node_keys requires a nodes file created by `chef-load precreate --per_node_keys`: set nodes_file or use_precreated_nodes")
	case !config.RunChefClient:
		return errors.New("per_node_keys requires chef_server_url")
	}
	return nil
}
