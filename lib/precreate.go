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
	"context"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chef/chef"
	log "github.com/sirupsen/logrus"
)

const (
	// maxRequestAttempts is how many times one API call is tried before the
	// node is counted as failed.
	maxRequestAttempts = 6
	// maxForbiddenAttempts is how many times a 403 is tried before it is
	// treated as a real permission error. A loaded Chef Server returns
	// transient 403s, but a bad key or missing permission must fail fast.
	maxForbiddenAttempts = 3
	// maxConsecutiveFailures aborts the run when this many nodes in a row fail,
	// so a dead or misconfigured server is not hammered for hours.
	maxConsecutiveFailures = 100

	progressInterval = 5 * time.Second
)

// Retry delays are variables so tests can shorten them.
var (
	retryBaseDelay = 500 * time.Millisecond
	retryMaxDelay  = 30 * time.Second
)

// ErrTooManyFailures is returned when precreate aborts because the server keeps
// rejecting requests.
var ErrTooManyFailures = errors.New("aborting: too many consecutive node failures")

// PrecreateResult summarizes a precreate run.
type PrecreateResult struct {
	Total   int
	Created int // nodes that needed at least one object created
	Existed int // nodes whose client and node already existed on the server
	Failed  int
	Elapsed time.Duration
	// Skipped is the number of requested nodes that were never attempted
	// because the run was interrupted or aborted.
	Skipped int
}

// precreator carries the state shared by all precreate workers.
type precreator struct {
	config   *Config
	client   chef.Client
	requests chan *request
	throttle *throttle
	verify   bool

	known map[string]NodeSpec // nodes already in the manifest, by name
	mw    *manifestWriter

	policyMu sync.Mutex
	policies map[string]*PolicyDocument // keyed by group/name; nil = lookup failed

	keysOnce sync.Once // reads back keys of earlier runs (per_node_keys)
	keys     *nodeKeyStore
	keysErr  error

	created, existed, failed atomic.Int64
	consecutiveFailures      atomic.Int64
}

// Precreate creates the clients and nodes for config.NumNodes nodes on the Chef
// Server, paced by config.PrecreateRate, and records them in the nodes file so
// later `chef-load start` runs can use them. It can be re-run safely: nodes
// that already exist are left untouched.
func Precreate(ctx context.Context, config *Config) (*PrecreateResult, error) {
	if err := validatePrecreateConfig(config); err != nil {
		return nil, err
	}
	setupRequestLogger(config)

	client, err := getAPIClient(config)
	if err != nil {
		return nil, err
	}

	header := ManifestHeader{
		NodeNamePrefix: config.NodeNamePrefix,
		NumNodes:       config.NumNodes,
		LoadMode:       config.LoadMode,
		PolicyGroup:    config.PolicyGroup,
		ChefServerURL:  config.ChefServerURL,
		CreatedAt:      time.Now().UTC(),
	}

	var existing *Manifest
	if _, statErr := os.Stat(config.NodesFile); statErr == nil {
		existing, err = ReadManifest(config.NodesFile)
		if err != nil {
			return nil, fmt.Errorf("cannot resume from existing nodes file: %w", err)
		}
		if existing.Header.NodeNamePrefix != config.NodeNamePrefix {
			return nil, fmt.Errorf("%s was created for node_name_prefix %q but the prefix is %q; use a different nodes_file",
				config.NodesFile, existing.Header.NodeNamePrefix, config.NodeNamePrefix)
		}
		if config.PerNodeKeys && existing.Header.Version < 2 {
			return nil, fmt.Errorf("%s is a version %d nodes file that cannot hold keys; use a different nodes_file for per_node_keys",
				config.NodesFile, existing.Header.Version)
		}
		if normalizeServerURL(existing.Header.ChefServerURL) != normalizeServerURL(config.ChefServerURL) {
			return nil, fmt.Errorf("%s was created for %s but chef_server_url is %s; use a different nodes_file",
				config.NodesFile, existing.Header.ChefServerURL, config.ChefServerURL)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}

	mw, err := openManifestWriter(config.NodesFile, header, existing, config.PerNodeKeys || manifestHasKeys(existing))
	if err != nil {
		return nil, fmt.Errorf("cannot open nodes file %s: %w", config.NodesFile, err)
	}

	p := &precreator{
		config:   config,
		client:   client,
		requests: make(chan *request),
		throttle: newThrottle(config.PrecreateRate),
		verify:   config.PrecreateVerify,
		known:    map[string]NodeSpec{},
		mw:       mw,
		policies: map[string]*PolicyDocument{},
	}
	if existing != nil {
		for _, n := range existing.Nodes {
			p.known[n.Name] = n
		}
	}

	log.WithFields(log.Fields{
		"nodes":       config.NumNodes,
		"rate":        config.PrecreateRate,
		"concurrency": config.PrecreateConcurrency,
		"verify":      config.PrecreateVerify,
		"nodes_file":  config.NodesFile,
		"in_file":     len(p.known),
	}).Info("Pre-creating nodes")

	// Aggregate API requests for the final profile.
	requestAggregator := make(amountOfRequests)
	statsDone := make(chan struct{})
	go func() {
		defer close(statsDone)
		for req := range p.requests {
			requestAggregator.addRequest(request{Method: req.Method, Url: req.Url, StatusCode: req.StatusCode})
		}
	}()

	start := time.Now()
	runErr := p.run(ctx)

	close(p.requests)
	<-statsDone
	if cerr := mw.Close(); cerr != nil && runErr == nil {
		runErr = fmt.Errorf("could not write nodes file: %w", cerr)
	}

	result := &PrecreateResult{
		Total:   config.NumNodes,
		Created: int(p.created.Load()),
		Existed: int(p.existed.Load()),
		Failed:  int(p.failed.Load()),
		Elapsed: time.Since(start),
	}
	result.Skipped = result.Total - result.Created - result.Existed - result.Failed
	printAPIRequestProfile(start, requestAggregator)
	return result, runErr
}

func validatePrecreateConfig(config *Config) error {
	switch {
	case config.ChefServerURL == "" || !config.RunChefClient:
		return errors.New("chef_server_url is required to pre-create nodes")
	case config.ClientName == "" || config.ClientKey == "":
		return errors.New("client_name and client_key are required to pre-create nodes")
	case config.NumNodes <= 0:
		return errors.New("num_nodes must be greater than 0")
	case config.NodesFile == "":
		return errors.New("nodes_file must be set")
	case config.PerNodeKeysCacheSize < 0:
		return errors.New("per_node_keys_cache_size must be 0 or greater")
	case config.PrecreateRate < 0:
		return errors.New("rate must be 0 (unlimited) or greater")
	case config.PrecreateConcurrency < 1:
		return errors.New("concurrency must be at least 1")
	}
	switch config.LoadMode {
	case "legacy":
	case "policyfile", "mixed":
		if config.PolicyGroup == "" || (config.PolicyName == "" && len(config.Policyfiles) == 0) {
			return fmt.Errorf("policy_group and policy_name (or policyfiles) are required when load_mode is %q", config.LoadMode)
		}
	default:
		return fmt.Errorf("load_mode must be legacy, policyfile or mixed, not %q", config.LoadMode)
	}
	return nil
}

// run feeds node indexes to the workers until all are done, the context is
// canceled, or too many nodes in a row fail.
func (p *precreator) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var abort atomic.Bool
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < p.config.PrecreateConcurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				if p.precreateNode(ctx, index) {
					p.consecutiveFailures.Store(0)
					continue
				}
				if ctx.Err() != nil {
					continue
				}
				if p.consecutiveFailures.Add(1) >= maxConsecutiveFailures {
					abort.Store(true)
					cancel()
				}
			}
		}()
	}

	progressDone := make(chan struct{})
	go p.reportProgress(progressDone)

	feedErr := func() error {
		defer close(jobs)
		for i := 0; i < p.config.NumNodes; i++ {
			// Pace the producer so no more than `rate` nodes/second start.
			if err := p.throttle.Wait(ctx); err != nil {
				return err
			}
			select {
			case jobs <- i:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}()
	wg.Wait()
	close(progressDone)

	switch {
	case abort.Load():
		return ErrTooManyFailures
	case feedErr != nil:
		return feedErr
	}
	return nil
}

func (p *precreator) reportProgress(done <-chan struct{}) {
	ticker := time.NewTicker(progressInterval)
	defer ticker.Stop()
	start := time.Now()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			finished := p.created.Load() + p.existed.Load() + p.failed.Load()
			log.WithFields(log.Fields{
				"done":         finished,
				"total":        p.config.NumNodes,
				"created":      p.created.Load(),
				"existed":      p.existed.Load(),
				"failed":       p.failed.Load(),
				"current_rate": p.throttle.Rate(),
				"avg_per_sec":  float64(finished) / time.Since(start).Seconds(),
			}).Info("Pre-create progress")
		}
	}
}

// precreateNode makes sure the client and node at index exist on the server and
// are recorded in the nodes file. It reports whether the node is complete.
func (p *precreator) precreateNode(ctx context.Context, index int) bool {
	name := NodeName(p.config.NodeNamePrefix, index)
	spec, inManifest := p.known[name]
	if !inManifest {
		spec = newNodeSpec(p.config, index)
	}

	createdAny := false
	newKey := false // a key was generated now and must be written to the nodes file

	clientExists := false
	if p.verify {
		status, err := p.call(ctx, name, "GET", "clients/"+name, nil, nil)
		if err != nil {
			return p.fail(name, "check client", err)
		}
		clientExists = status == http.StatusOK
		if clientExists && p.config.PerNodeKeys && !spec.HasKey() {
			warnUnknownKey(name)
		}
	}
	if !clientExists {
		body := newClientBody(p.config, name)
		if p.config.ChefServerCreatesClientKey || p.config.PerNodeKeys {
			body["create_key"] = true
		}
		var keyResp clientKeyResponse
		status, err := p.call(ctx, name, "POST", "clients", body, &keyResp)
		if err != nil {
			return p.fail(name, "create client", err)
		}
		createdAny = createdAny || status != http.StatusConflict
		switch {
		case status == http.StatusConflict && p.config.PerNodeKeys && !spec.HasKey():
			// The server holds a key we do not know. Never rotate it silently.
			warnUnknownKey(name)
		case status != http.StatusConflict && p.config.PerNodeKeys:
			key, kerr := keyResp.encodedKey()
			if kerr != nil {
				return p.fail(name, "read the new client's key", kerr)
			}
			spec.PrivateKey = key
			newKey = true
		}
	}

	nodeExists := false
	if p.verify {
		var serverNode chef.Node
		status, err := p.call(ctx, name, "GET", "nodes/"+name, nil, &serverNode)
		if err != nil {
			return p.fail(name, "check node", err)
		}
		if status == http.StatusOK {
			nodeExists = true
			if p.config.PerNodeKeys && spec.HasKey() {
				if newKey {
					log.WithField("node_name", name).Warn("Node already exists and was not created by its own client: the node's client may lack " +
						"update permission on it. Delete the node and run precreate again")
				} else {
					log.WithField("node_name", name).Debug("Node already exists; assuming it was created by its own client")
				}
			}
			if !inManifest {
				// The server is the source of truth for a node we did not create.
				spec = specFromServerNode(p.config, index, serverNode)
			}
		}
	}
	if !nodeExists {
		body := p.buildNode(ctx, spec)
		// With per-node keys the node is created by its own client, as a real
		// first chef-client run does: that gives the client (not only the
		// admins) update permission on it. An admin-created node would answer
		// the client's own PUT with 403.
		creator := p.client
		if p.config.PerNodeKeys {
			nc, ok, cerr := p.nodeClient(&spec)
			switch {
			case cerr != nil:
				return p.fail(name, "prepare the node's own client", cerr)
			case ok:
				creator = nc
			default:
				log.WithField("node_name", name).Warn("No private key for this client: creating the node as the admin client; " +
					"the node's own client may lack update permission on it")
			}
		}
		status, err := p.callAs(ctx, creator, name, "POST", "nodes", body, nil)
		if err != nil {
			return p.fail(name, "create node", err)
		}
		createdAny = createdAny || status != http.StatusConflict
	}

	if !inManifest || newKey {
		if err := p.mw.Append(spec); err != nil {
			return p.fail(name, "write nodes file", err)
		}
	}
	if createdAny {
		p.created.Add(1)
	} else {
		p.existed.Add(1)
	}
	p.throttle.Success()
	return true
}

func (p *precreator) fail(name, what string, err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	p.failed.Add(1)
	log.WithFields(log.Fields{"node_name": name, "error": err}).Errorf("Could not %s", what)
	return false
}

// call performs one API request with retries. 429, 5xx and transport errors are
// retried with exponential backoff (and slow the whole run down); 403 is retried
// up to maxForbiddenAttempts times because a loaded server returns it
// transiently; 404 and 409 are returned as normal statuses; any other status
// is an error.
func (p *precreator) call(ctx context.Context, nodeName, method, url string, body, v interface{}) (int, error) {
	return p.callAs(ctx, p.client, nodeName, method, url, body, v)
}

// callAs is call with an explicit client, used to sign as a node's own identity.
func (p *precreator) callAs(ctx context.Context, client chef.Client, nodeName, method, url string, body, v interface{}) (int, error) {
	delay := retryBaseDelay
	var lastErr error
	for attempt := 1; attempt <= maxRequestAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		res, err := apiRequest(client, nodeName, p.config.ChefVersion, method, url, body, v, nil, p.requests) //nolint:bodyclose
		status := 0
		if res != nil {
			status = res.StatusCode
		}
		switch {
		case err == nil:
			return status, nil
		case status == http.StatusNotFound || status == http.StatusConflict:
			return status, nil
		case status == http.StatusForbidden && attempt < maxForbiddenAttempts:
			// An overloaded Chef Server can answer 403 when its authz lookup
			// times out, so retry a few times. A real permission problem
			// returns 403 every time and fails after maxForbiddenAttempts.
		case res != nil && status >= 400 && status < 500 && status != http.StatusTooManyRequests && status != http.StatusRequestTimeout:
			return status, fmt.Errorf("%s %s: HTTP %d", method, url, status)
		}
		// Transport error, 403 under load, 408, 429 or 5xx: back off and retry.
		lastErr = err
		p.throttle.Backoff()
		if attempt < maxRequestAttempts {
			sleep := delay
			delay *= 2
			if delay > retryMaxDelay {
				delay = retryMaxDelay
			}
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-time.After(sleep):
			}
		}
	}
	return 0, fmt.Errorf("%s %s: giving up after %d attempts: %w", method, url, maxRequestAttempts, lastErr)
}

// buildNode returns the full node object created on the server: ohai automatic
// attributes, the policy or run_list/environment assignment, and tags.
func (p *precreator) buildNode(ctx context.Context, spec NodeSpec) chef.Node {
	var policy *PolicyDocument
	if spec.UsesPolicyfile() {
		policy = p.policyFor(ctx, spec)
	}
	return buildPrecreatedNode(p.config, spec, policy)
}

// policyFor fetches (once per policy) the policy document so that precreated
// nodes carry the same recipes and revision a real converge would record. A
// failed lookup is not fatal: the node is created without them and the first
// chef-load run fills them in.
func (p *precreator) policyFor(ctx context.Context, spec NodeSpec) *PolicyDocument {
	key := spec.PolicyGroup + "/" + spec.PolicyName
	p.policyMu.Lock()
	defer p.policyMu.Unlock()
	if doc, ok := p.policies[key]; ok {
		return doc
	}
	var doc PolicyDocument
	status, err := p.call(ctx, spec.Name, "GET", "policy_groups/"+spec.PolicyGroup+"/policies/"+spec.PolicyName, nil, &doc)
	if err != nil || status != http.StatusOK {
		log.WithFields(log.Fields{"policy_group": spec.PolicyGroup, "policy_name": spec.PolicyName, "status": status, "error": err}).
			Warn("Could not fetch policy document; nodes will be created without policy revision and recipes")
		p.policies[key] = nil
		return nil
	}
	p.policies[key] = &doc
	return &doc
}

// buildPrecreatedNode builds the node object for spec. policy may be nil.
func buildPrecreatedNode(config *Config, spec NodeSpec, policy *PolicyDocument) chef.Node {
	node := chef.NewNode(spec.Name)
	node.AutomaticAttributes = loadOhai(config, spec.Name)
	node.AutomaticAttributes["ohai_time"] = time.Now().UTC().Unix()
	node.NormalAttributes = map[string]interface{}{"tags": genRandomTags()}

	if spec.UsesPolicyfile() {
		node.PolicyName = spec.PolicyName
		node.PolicyGroup = spec.PolicyGroup
		// chef-client sets chef_environment to the policy group for policyfile nodes.
		node.Environment = spec.PolicyGroup
		node.AutomaticAttributes["policy_name"] = spec.PolicyName
		node.AutomaticAttributes["policy_group"] = spec.PolicyGroup
		node.AutomaticAttributes["chef_environment"] = spec.PolicyGroup
		node.AutomaticAttributes["roles"] = []string{}
		if policy != nil {
			node.RunList = policy.RunList
			node.AutomaticAttributes["policy_revision"] = policy.RevisionID
			node.AutomaticAttributes["recipes"] = policyRunListRecipes(policy.RunList)
		}
		return node
	}

	node.Environment = spec.Environment
	node.RunList = spec.RunList
	node.AutomaticAttributes["chef_environment"] = spec.Environment
	return node
}

// specFromServerNode derives a NodeSpec from a node that already exists on the server.
func specFromServerNode(config *Config, index int, n chef.Node) NodeSpec {
	spec := NodeSpec{Type: recordTypeNode, Name: n.Name, Index: index, Mode: NodeModeLegacy}
	if spec.Name == "" {
		spec.Name = NodeName(config.NodeNamePrefix, index)
	}
	if n.PolicyName != "" {
		spec.Mode = NodeModePolicyfile
		spec.PolicyName = n.PolicyName
		spec.PolicyGroup = n.PolicyGroup
		return spec
	}
	spec.Environment = n.Environment
	spec.RunList = n.RunList
	return spec
}

// manifestHasKeys reports whether an existing nodes file already holds keys, so
// that it stays private even when this run does not add any.
func manifestHasKeys(m *Manifest) bool {
	if m == nil {
		return false
	}
	for _, n := range m.Nodes {
		if n.HasKey() {
			return true
		}
	}
	return false
}

func warnUnknownKey(name string) {
	log.WithField("node_name", name).Warn("Client already exists on the server and its private key is unknown; " +
		"recorded without a key. Delete the client and run precreate again to get one")
}

// nodeClient returns a copy of the shared client that signs as spec's node,
// reusing the shared transport. ok is false when the node has no key.
func (p *precreator) nodeClient(spec *NodeSpec) (chef.Client, bool, error) {
	var (
		sg  *requestSigner
		err error
	)
	switch {
	case spec.PrivateKey != "": // generated by this run
		var der []byte
		if der, err = base64.StdEncoding.DecodeString(spec.PrivateKey); err == nil {
			var key *rsa.PrivateKey
			if key, err = parseDERPrivateKey(der); err == nil {
				sg, err = newRequestSignerForKey(key, spec.Name, p.config.AuthProtocolVersion, p.config.ServerAPIVersion)
			}
		}
	case spec.keyLen > 0: // recorded by an earlier run
		p.keysOnce.Do(func() { p.keys, p.keysErr = openNodeKeyReader(p.config) })
		if p.keysErr != nil {
			return chef.Client{}, false, p.keysErr
		}
		sg, err = p.keys.load(spec)
	default:
		return chef.Client{}, false, nil
	}
	if err != nil {
		return chef.Client{}, false, errors.New("invalid private key for the node") // never echo key material
	}
	c, err := clientWithSigner(p.client, sg)
	return c, err == nil, err
}
