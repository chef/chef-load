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
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/go-chef/chef"
	log "github.com/sirupsen/logrus"
)

func apiRequest(nodeClient chef.Client, nodeName, chefVersion, method, url string,
	body, v interface{}, headers map[string]string, requests chan *request) (*http.Response, error) {
	return apiRequestPhase(phaseRun, nodeClient, nodeName, chefVersion, method, url, body, v, headers, requests)
}

// apiRequestPhase is apiRequest with an explicit phase (phaseEnroll or
// phaseRun), logged in the "phase" field.
func apiRequestPhase(phase string, nodeClient chef.Client, nodeName, chefVersion, method, url string,
	body, v interface{}, headers map[string]string, requests chan *request) (*http.Response, error) {

	var bodyJSON io.Reader = nil
	if body != nil {
		var err error
		bodyJSON, err = chef.JSONReader(body)
		if err != nil {
			log.WithField("error", err).Error("Could not convert data to JSON")
		}
	}

	req, err := nodeClient.NewRequest(method, url, bodyJSON)
	if err != nil {
		logURL, _ := redactURL(url)
		log.WithFields(log.Fields{"error": err, "method": method, "url": logURL}).Error("Could not create API request")
		return nil, err
	}
	req.Header.Set("X-Ops-Server-Api-Version", "1")
	req.Header.Set("X-Chef-Version", chefVersion)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	t0 := time.Now()
	res, err := nodeClient.Do(req, v)
	requestTime := time.Since(t0)
	statusCode := 999
	if res != nil {
		defer res.Body.Close()
		statusCode = res.StatusCode
	}

	logURL, _ := redactURL(req.URL.String())
	requests <- &request{
		Method:     req.Method,
		Url:        logURL,
		StatusCode: statusCode,
	}

	rec := requestRecord{
		NodeName:      nodeName,
		Method:        req.Method,
		URL:           req.URL.String(), // redacted when the line is written
		StatusCode:    statusCode,
		Duration:      requestTime,
		Phase:         phase,
		RequestBytes:  max(req.ContentLength, 0),
		ResponseBytes: -1,
		Err:           err,
		NoResponse:    res == nil,
	}
	if res != nil {
		rec.ResponseBytes = res.ContentLength
	}
	if err != nil && (statusCode < 200 || statusCode > 299) {
		// go-chef already read the error body of a non-2xx response.
		rec.BodyExcerpt = errorBodyExcerpt(err)
	}
	logAPIRequest(rec)

	if err != nil {
		return res, err
	}

	// Drain the body so the underlying connection can be reused.
	_, _ = io.Copy(io.Discard, res.Body)
	return res, err
}

// loadOhai returns the ohai automatic attributes for a node: the contents of
// ohai_json_file (when set) plus the fqdn, platform and ipaddress that every
// simulated node needs.
func loadOhai(config *Config, nodeName string) map[string]interface{} {
	ohaiJSON := map[string]interface{}{}
	if config.OhaiJSONFile != "" {
		ohaiJSON = parseJSONFile(config.OhaiJSONFile)
	}
	ohaiJSON["fqdn"] = nodeName
	if ohaiJSON["platform"] == nil {
		ohaiJSON["platform"] = "rhel"
	}
	if ohaiJSON["ipaddress"] == nil {
		ohaiJSON["ipaddress"] = "169.254.169.254"
	}
	return ohaiJSON
}

type apiClientKey struct {
	name, keyPath, serverURL string
	timeoutSeconds           int
	// sharedTransport is set in per_node_keys mode, see getSharedAPIClient.
	sharedTransport bool
}

var (
	apiClientsMu sync.Mutex
	apiClients   = map[apiClientKey]*chef.Client{}
)

// getAPIClient returns a Chef API client for the given credentials. Clients are
// cached so that every simulated chef-client run shares one HTTP transport (and
// its pool of keep-alive connections) and the private key is only read once.
//
// timeoutSeconds is the overall timeout of every request (0 = none).
func getAPIClient(clientName, privateKeyPath, chefServerURL string, timeoutSeconds int) (chef.Client, error) {
	return getAPIClientCached(clientName, privateKeyPath, chefServerURL, timeoutSeconds, false)
}

// getSharedAPIClient is getAPIClient for per_node_keys mode: the client (the
// admin one that creates the node clients as well as every node's own client)
// uses the one process-wide HTTP transport, so N identities share one
// connection pool and TLS session cache instead of N. The cache key includes
// the client name, which in this mode is the node name.
func getSharedAPIClient(clientName, privateKeyPath, chefServerURL string, timeoutSeconds int) (chef.Client, error) {
	return getAPIClientCached(clientName, privateKeyPath, chefServerURL, timeoutSeconds, true)
}

var (
	sharedTransportOnce sync.Once
	sharedTransport     *http.Transport
)

func getAPIClientCached(clientName, privateKeyPath, chefServerURL string, timeoutSeconds int, shared bool) (chef.Client, error) {
	timeoutSeconds = max(timeoutSeconds, 0)
	key := apiClientKey{clientName, privateKeyPath, chefServerURL, timeoutSeconds, shared}

	apiClientsMu.Lock()
	defer apiClientsMu.Unlock()
	if client, ok := apiClients[key]; ok {
		return *client, nil
	}

	privateKey, err := getPrivateKey(privateKeyPath)
	if err != nil {
		return chef.Client{}, err
	}

	// SkipSSL is intentional: chef-load is routinely pointed at servers that
	// use self-signed or private-CA certificates.
	client, err := chef.NewClient(&chef.Config{
		Name:    clientName,
		Key:     privateKey,
		BaseURL: chefServerURL,
		SkipSSL: true,
		Timeout: timeoutSeconds,
	})
	if err != nil {
		return chef.Client{}, fmt.Errorf("could not create API client: %w", err)
	}

	// The default of 2 idle connections per host causes constant reconnects
	// (and TLS handshakes) when thousands of runs share this transport.
	if tr, ok := client.Client.Transport.(*http.Transport); ok {
		tr.MaxIdleConns = 1024
		tr.MaxIdleConnsPerHost = 1024
		tr.IdleConnTimeout = 90 * time.Second
		if shared {
			// The first client's transport (go-chef's settings plus the
			// limits above) becomes the one every shared client uses.
			sharedTransportOnce.Do(func() { sharedTransport = tr })
			client.Client = &http.Client{Transport: sharedTransport, Timeout: client.Client.Timeout}
		}
	}

	apiClients[key] = client
	return *client, nil
}

func getPrivateKey(privateKeyPath string) (string, error) {
	fileContent, err := os.ReadFile(privateKeyPath) //nolint:gosec
	if err != nil {
		return "", fmt.Errorf("could not read private key %s: %w", privateKeyPath, err)
	}
	return string(fileContent), nil
}

type jsonFileCacheEntry struct {
	modTime time.Time
	size    int64
	raw     []byte
}

var (
	jsonFileCacheMu sync.Mutex
	jsonFileCache   = map[string]jsonFileCacheEntry{}
)

// readJSONFile returns the raw contents of a file, re-reading it from disk only
// when its size or modification time changes.
func readJSONFile(jsonFile string) ([]byte, error) {
	info, err := os.Stat(jsonFile)
	if err != nil {
		return nil, err
	}

	jsonFileCacheMu.Lock()
	defer jsonFileCacheMu.Unlock()
	if entry, ok := jsonFileCache[jsonFile]; ok && entry.size == info.Size() && entry.modTime.Equal(info.ModTime()) {
		return entry.raw, nil
	}
	raw, err := os.ReadFile(jsonFile)
	if err != nil {
		return nil, err
	}
	jsonFileCache[jsonFile] = jsonFileCacheEntry{modTime: info.ModTime(), size: info.Size(), raw: raw}
	return raw, nil
}

// parseJSONFile decodes a JSON object from a file. The file contents are cached,
// but a fresh map is decoded on every call because callers modify the result.
func parseJSONFile(jsonFile string) map[string]interface{} {
	jsonContent := map[string]interface{}{}

	raw, err := readJSONFile(jsonFile)
	if err != nil {
		log.WithField("error", err).Errorf("Could not open JSON file %s", jsonFile)
		return jsonContent
	}

	if err := json.Unmarshal(raw, &jsonContent); err != nil {
		log.WithField("error", err).Errorf("Could not decode JSON file %s", jsonFile)
		return map[string]interface{}{}
	}
	return jsonContent
}

type amountOfRequests map[request]uint64

var bookshelfRE = regexp.MustCompile("/bookshelf/.*")
var nodeRE = regexp.MustCompile(`(/(?:nodes|clients)/.*-)\d+(/.*)?`)
var rolesRE = regexp.MustCompile("/roles/.*")
var cookbookArtifactRE = regexp.MustCompile("/cookbook_artifacts/[^/]+/[^/]+")
var policyGroupRE = regexp.MustCompile("/policy_groups/[^/]+/policies/[^/]+")

func (a amountOfRequests) addRequest(req request) {
	// bookshelf/anything -> bookshelf/<...>
	req.Url = bookshelfRE.ReplaceAllString(req.Url, "/bookshelf/<...>")
	// nodes|clients/prefix-number[/object] -> nodes|clients/prefix<N>[/object]
	req.Url = nodeRE.ReplaceAllString(req.Url, "$1<N>$2")
	// We may want to further aggregate based on object type
	// roles/anything -> roles/<ROLENAME>
	req.Url = rolesRE.ReplaceAllString(req.Url, "/roles/<ROLENAME>")
	// cookbook_artifacts/<name>/<identifier> -> cookbook_artifacts/<NAME>/<IDENTIFIER>
	req.Url = cookbookArtifactRE.ReplaceAllString(req.Url, "/cookbook_artifacts/<NAME>/<IDENTIFIER>")
	// policy_groups/<group>/policies/<name> -> policy_groups/<GROUP>/policies/<NAME>
	req.Url = policyGroupRE.ReplaceAllString(req.Url, "/policy_groups/<GROUP>/policies/<NAME>")
	a[req]++
}

func printAPIRequestProfile(startTime time.Time, numRequests map[request]uint64) {
	log.Info("Printing profile of API requests")

	var (
		requests    []request
		maxAmount   uint64
		totalAmount uint64
	)

	for request, amount := range numRequests {
		requests = append(requests, request)
		if amount > maxAmount {
			maxAmount = amount
		}
		totalAmount += amount
	}

	sort.Slice(requests, func(i, j int) bool {
		switch {
		case requests[i].Url < requests[j].Url:
			return true
		case requests[i].Url == requests[j].Url:
			switch {
			case requests[i].Method < requests[j].Method:
				return true
			case requests[i].Method == requests[j].Method:
				if requests[i].StatusCode < requests[j].StatusCode {
					return true
				}
			}
		}
		return false
	})
	elapsed := time.Since(startTime)
	log.Info(fmt.Sprintf("Total API Requests: %d over %s. RPS: %d", totalAmount, elapsed, int32(float64(totalAmount)/elapsed.Seconds())))
	amountHeader := "Subtotal"
	amountFieldWidth := len(amountHeader)
	if maxAmountWidth := len(strconv.FormatUint(maxAmount, 10)); maxAmountWidth > amountFieldWidth {
		amountFieldWidth = maxAmountWidth
	}
	log.Info(fmt.Sprintf("%% of Total | %-*s | Status | Method | URL", amountFieldWidth, amountHeader))
	for _, request := range requests {
		count := numRequests[request]
		percentOfTotal := float64(count) / float64(totalAmount) * 100.0
		log.Info(fmt.Sprintf("%-10.2f   %-*d   %-6d   %-6s   %s",
			percentOfTotal, amountFieldWidth, count, request.StatusCode, request.Method, request.Url))
	}
}
