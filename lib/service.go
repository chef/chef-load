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
	logger.Formatter = UTCFormatter{&log.JSONFormatter{TimestampFormat: time.RFC3339Nano}}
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

// allClientsBusyMsg is the text chef-support counts (one line per occurrence)
// in the stdout log of chef-load.
const allClientsBusyMsg = "All clients busy, waiting for one to complete before next run. Server may be responding slowly"

// logAllClientsBusy reports a 100 ms wait without a free node slot. It goes to
// log_file through the logger (timestamped JSON) and, unchanged in meaning, to
// stdout with a timestamp: chef-support counts the lines of the stdout log
// that contain the text, so removing it from there would read as no
// backlog.
func logAllClientsBusy() {
	now := time.Now().UTC()
	logger.WithField("host", identityFields()["host"]).Warn(allClientsBusyMsg)
	fmt.Printf("%s %s\n", now.Format(time.RFC3339Nano), allClientsBusyMsg)
}

// Start runs the continuous load until it is interrupted. When
// config.NodesFile is set the nodes are taken from that pre-created nodes file.
func Start(config *Config) error {
	var (
		requestAggregator = make(amountOfRequests)
		requests          = make(chan *request)
		specs             []NodeSpec
	)

	if config.NodesFile != "" {
		manifest, err := ReadManifest(config.NodesFile)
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
		config.NumNodes = len(specs)
		config.NodeReplacementRate = 0
		config.SkipClientCreation = true
	}
	if config.NumNodes <= 0 {
		return fmt.Errorf("num_nodes must be greater than 0")
	}

	if err := ValidatePerNodeKeys(config); err != nil {
		return err
	}

	setupRequestLogger(config)

	if config.PerNodeKeys {
		// Make or check every initial node's key before any run starts.
		// Pre-created nodes (and skip_client_creation) must already have
		// theirs: the server knows only the public half.
		names := make([]string, config.NumNodes)
		for i := range names {
			if specs != nil {
				names[i] = specs[i].Name
			} else {
				names[i] = NodeName(config.NodeNamePrefix, i)
			}
		}
		started := time.Now()
		generated, err := prepareNodeKeys(config.NodeKeyDir, names, !config.SkipClientCreation)
		if err != nil {
			return err
		}
		log.WithFields(log.Fields{"node_key_dir": config.NodeKeyDir, "nodes": len(names), "generated": generated, "elapsed": time.Since(started).Round(time.Millisecond).String()}).Info("Node keys ready")
	}

	log.WithFields(log.Fields{
		"per_node_keys":       config.PerNodeKeys,
		"identity":            identityLabel(config, "<node_name>"),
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
	targetPerMin := float64(config.NumNodes) / float64(config.Interval)
	go logLoadStats(stats, loadStatsInterval, config.NumNodes, targetPerMin, nil)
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
				// The period since the last statistics line would be lost.
				flushLoadStats(stats, time.Now(), config.NumNodes, targetPerMin)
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
			nodes[i] = runner{NodeName: specs[i].Name, Spec: &specs[i]}
		} else {
			nodes[i] = runner{NodeName: NodeName(config.NodeNamePrefix, nodeNameIdx), FirstRun: true}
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
			// TODO Check errors!
			var (
				dataCollectorClient, _ = NewDataCollectorClient(&DataCollectorConfig{
					Token:   config.DataCollectorToken,
					URL:     config.DataCollectorURL,
					SkipSSL: true,
				}, requests)

				chefServerURL, _ = url.ParseRequestURI(config.ChefServerURL)
			)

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
			dataCollectorClient, _ := NewDataCollectorClient(&DataCollectorConfig{
				Token:   config.DataCollectorToken,
				URL:     config.DataCollectorURL,
				SkipSSL: true,
			}, requests)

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
				nodes[n] = runner{NodeName: NodeName(config.NodeNamePrefix, nodeNameIdx), FirstRun: true}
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
			logAllClientsBusy()
			stats.busyTimeout()
			stats.waitUntil(&waitStart, time.Now()) // book the wait so far in the current period
			timeout = true
		}
	}
}
