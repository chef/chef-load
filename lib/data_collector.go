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

// Cheers! https://github.com/go-chef/chef/blob/master/http.go

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/go-chef/chef"
	"github.com/google/uuid"
	log "github.com/sirupsen/logrus"
)

// DataCollectorConfig holds our configuration for the Data Collector
type DataCollectorConfig struct {
	Token   string
	URL     string
	SkipSSL bool
	Timeout time.Duration
}

// DataCollectorClient has our configured HTTP client, our Token and the URL
type DataCollectorClient struct {
	Client   *http.Client
	Token    string
	URL      *url.URL
	Requests chan *request
}

type expandedRunListItem struct {
	ItemType string  `json:"type"`
	Name     string  `json:"name"`
	Version  *string `json:"version"`
	Skipped  bool    `json:"skipped"`
}

// NewDataCollectorClient builds our Client struct with our Config
func NewDataCollectorClient(cfg *DataCollectorConfig, reqChan chan *request) (*DataCollectorClient, error) {
	URL, err := url.Parse(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("invalid data_collector_url %q: %w", cfg.URL, err)
	}

	// One transport serves every simulated run that shares this client, so
	// keep-alive connections are reused; the idle pool is bounded.
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: cfg.SkipSSL}, //nolint:gosec
		MaxIdleConns:        dataCollectorMaxIdleConns,
		MaxIdleConnsPerHost: dataCollectorMaxIdleConns,
		IdleConnTimeout:     90 * time.Second,
	}

	c := &DataCollectorClient{
		Client: &http.Client{
			Transport: tr,
			Timeout:   cfg.Timeout * time.Second,
		},
		URL:      URL,
		Token:    cfg.Token,
		Requests: reqChan,
	}
	return c, nil
}

// dataCollectorMaxIdleConns bounds the idle keep-alive connections kept per
// data-collector client.
const dataCollectorMaxIdleConns = 256

type dataCollectorClientKey struct {
	url, token string
	requests   chan *request
}

var (
	dataCollectorClientsMu sync.Mutex
	dataCollectorClients   = map[dataCollectorClientKey]*DataCollectorClient{}
)

// getDataCollectorClient returns the data-collector client for the configured
// URL and token, creating it once. Every run shares its HTTP transport, like
// getAPIClient does for the Chef Server.
func getDataCollectorClient(config *Config, requests chan *request) (*DataCollectorClient, error) {
	key := dataCollectorClientKey{config.DataCollectorURL, config.DataCollectorToken, requests}
	dataCollectorClientsMu.Lock()
	defer dataCollectorClientsMu.Unlock()
	if c, ok := dataCollectorClients[key]; ok {
		return c, nil
	}
	c, err := NewDataCollectorClient(&DataCollectorConfig{Token: config.DataCollectorToken, URL: config.DataCollectorURL, SkipSSL: true}, requests)
	if err != nil {
		return nil, err
	}
	dataCollectorClients[key] = c
	return c, nil
}

// Update the data collector endpoint with our map
func (dcc *DataCollectorClient) Update(nodeName string, body interface{}) (*http.Response, error) {
	var bodyJSON io.Reader = nil
	if body != nil {
		var err error
		// TODO: @afiune check panic!?
		bodyJSON, err = chef.JSONReader(body)
		if err != nil {
			return nil, err
		}
	}

	// Create an HTTP Request
	req, err := http.NewRequestWithContext(context.Background(), "POST", dcc.URL.String(), bodyJSON)
	if err != nil {
		return nil, err
	}

	// Set our headers
	req.Header.Set("Content-Type", "application/json")
	if dcc.Token != "dev" {
		req.Header.Set("x-data-collector-auth", "version=1.0")
		req.Header.Set("x-data-collector-token", dcc.Token)
	} else {
		req.Header.Set("Authorization", "Bearer dev")
	}

	// Do request
	t0 := time.Now()
	res, err := dcc.Client.Do(req)
	requestTime := time.Since(t0)
	statusCode := 999
	if res != nil {
		defer res.Body.Close()
		statusCode = res.StatusCode
	}
	dcc.Requests <- &request{Method: req.Method, Url: req.URL.String(), StatusCode: statusCode}
	logger.WithFields(log.Fields{
		"name":                 nodeName,
		"method":               req.Method,
		"url":                  req.URL.String(),
		"status_code":          statusCode,
		"headers":              req.Header,
		"request_time_seconds": float64(requestTime.Nanoseconds()/1e6) / 1000,
	}).Info("API Request")

	//logger.Infof(req.)

	if res != nil {
		if res.StatusCode < 200 || res.StatusCode > 299 {
			// Drain so the keep-alive connection can be reused.
			_, _ = io.Copy(io.Discard, res.Body)
			return res, fmt.Errorf("POST %s: %s", dcc.URL.String(), res.Status)
		}
	}

	if err != nil {
		return res, err
	}

	_, _ = io.Copy(io.Discard, res.Body)
	return res, err
}

func chefAutomateSendMessage(client *DataCollectorClient, nodeName string, body interface{}) (int, error) {
	code := 999
	res, err := client.Update(nodeName, body) //nolint:bodyclose
	if res != nil {
		code = res.StatusCode
	}
	return code, err
}

func dataCollectorRunStart(config *Config, nodeName, chefServerFQDN, orgName string,
	runUUID, nodeUUID uuid.UUID, startTime time.Time) interface{} {

	if chefServerFQDN == "" {
		chefServerURL, _ := url.Parse(config.ChefServerURL)
		chefServerFQDN = chefServerURL.Host
	}

	body := map[string]interface{}{
		"chef_server_fqdn":  chefServerFQDN,
		"entity_uuid":       nodeUUID.String(),
		"id":                runUUID.String(),
		"message_version":   "1.1.0",
		"message_type":      "run_start",
		"node_name":         nodeName,
		"organization_name": orgName,
		"run_id":            runUUID.String(),
		"source":            "chef_client",
		"start_time":        startTime.Format(DateTimeFormat),
	}
	return body
}

// TODO: (@afiune) Refactor this so we dont pass so many arguments
// expandedRunListID is the value used for the "id" field of the expanded_run_list
// object in the run_converge data collector message.  For traditional
// environment/role-based runs this should be the chef environment name
// (e.g. "_default").  For policyfile-based runs it must be "_policy_node".
func dataCollectorRunStop(_ *Config, node chef.Node, nodeName, chefServerFQDN, orgName, status string,
	runList, expandedRunList runList, runUUID, nodeUUID uuid.UUID,
	startTime, endTime time.Time, convergeJSON map[string]interface{},
	expandedRunListID string) interface{} {

	convergedRunList := []interface{}{}
	var convergedExpandedRunListMap map[string]interface{}
	if convergeJSON["run_list"] != nil && convergeJSON["expanded_run_list"] != nil {
		convergedRunList = convergeJSON["run_list"].([]interface{})
		convergedExpandedRunListMap = convergeJSON["expanded_run_list"].(map[string]interface{})
	} else {
		for _, v := range runList.toStringSlice() {
			convergedRunList = append(convergedRunList, v)
		}

		var expandedRunListItems []expandedRunListItem
		for _, runListItem := range expandedRunList {
			erli := expandedRunListItem{
				Name:     runListItem.name,
				ItemType: runListItem.itemType,
				Skipped:  false,
			}
			if runListItem.version != "" {
				version := runListItem.version
				erli.Version = &version
			}
			expandedRunListItems = append(expandedRunListItems, erli)
		}

		expandedRunListItemsInterface := []interface{}{}
		for _, v := range expandedRunListItems {
			expandedRunListItemsInterface = append(expandedRunListItemsInterface, v)
		}

		convergedExpandedRunListMap = map[string]interface{}{
			"id":       expandedRunListID,
			"run_list": expandedRunListItemsInterface,
		}
	}

	resourcesJSON := []interface{}{}
	if convergeJSON["resources"] != nil {
		resourcesJSON = convergeJSON["resources"].([]interface{})
	}

	body := map[string]interface{}{
		"chef_server_fqdn":       chefServerFQDN,
		"entity_uuid":            nodeUUID.String(),
		"id":                     runUUID.String(),
		"message_version":        "1.1.0",
		"message_type":           "run_converge",
		"node_name":              nodeName,
		"organization_name":      orgName,
		"run_id":                 runUUID.String(),
		"source":                 "chef_client",
		"start_time":             startTime.Format(DateTimeFormat),
		"end_time":               endTime.Format(DateTimeFormat),
		"status":                 status,
		"run_list":               convergedRunList,
		"expanded_run_list":      convergedExpandedRunListMap,
		"node":                   node,
		"resources":              resourcesJSON,
		"total_resource_count":   0,
		"updated_resource_count": 0,
	}
	return body
}

// syntheticComplianceReport returns a minimal but structurally valid InSpec
// JSON report body for use when the compliance phase is enabled but no
// compliance_status_json_file has been provided.  It matches the shape
// produced by InSpec's json-automate reporter with no profiles configured,
// which is what a freshly bootstrapped node with compliance phase enabled
// but no profiles assigned would send.
func syntheticComplianceReport() map[string]interface{} {
	return map[string]interface{}{
		"version":    "6.0.0",
		"statistics": map[string]interface{}{"duration": 0.001},
		"profiles":   []interface{}{},
	}
}

func dataCollectorComplianceReport(node NodeDetails, reportUUID, runUUID uuid.UUID, endTime time.Time, complianceJSON map[string]interface{}) interface{} {
	body := complianceJSON
	body["type"] = "inspec_report"
	body["node_name"] = node.name
	body["environment"] = node.environment
	body["report_uuid"] = reportUUID
	body["node_uuid"] = node.nodeUUID
	// run_uuid links this compliance report back to the chef-client CCR that
	// triggered it, matching what chef-client's compliance phase sends.
	body["run_uuid"] = runUUID
	body["roles"] = node.roles
	body["recipes"] = node.recipes
	body["end_time"] = endTime.Format(DateTimeFormat)
	body["source_fqdn"] = node.sourceFqdn
	body["fqdn"] = node.fqdn
	body["organization_name"] = node.orgName
	body["policy_group"] = node.policyGroup
	body["policy_name"] = node.policyName
	body["chef_tags"] = node.chefTags
	body["ipaddress"] = node.ipAddr

	if body["controls"] != nil {
		delete(body, "controls")
	}
	return body
}
