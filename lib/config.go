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
)

type Platform struct {
	Name     string   `toml:"name"`
	Target   string   `toml:"target"`
	Profiles []string `toml:"profiles"`
}

type Samples struct {
	Platforms []Platform `mapstructure:"platforms"`
}

type Simulation struct {
	Days          int    `mapstructure:"days"`
	Nodes         int    `mapstructure:"nodes"`
	MaxScans      int    `mapstructure:"max_scans"`
	TotalMaxScans int    `mapstructure:"total_max_scans"`
	SampleFormat  string `mapstructure:"format"`
}

type Statistics struct {
	Sets []Set `mapstructure:"sets"`
}

type Set struct {
	Nodes      int `mapstructure:"nodes"`
	ScanPerDay int `mapstructure:"scan_per_day"`
}

type Matrix struct {
	Samples    Samples    `mapstructure:"samples"`
	Simulation Simulation `mapstructure:"simulation"`
	Statistics Statistics `mapstructure:"statistics"`
}

type Config struct {
	RunChefClient                bool
	LogFile                      string     `mapstructure:"log_file"`
	ChefServerURL                string     `mapstructure:"chef_server_url"`
	ClientName                   string     `mapstructure:"client_name"`
	ClientKey                    string     `mapstructure:"client_key"`
	DataCollectorURL             string     `mapstructure:"data_collector_url"`
	DataCollectorToken           string     `mapstructure:"data_collector_token"`
	OhaiJSONFile                 string     `mapstructure:"ohai_json_file"`
	ConvergeStatusJSONFile       string     `mapstructure:"converge_status_json_file"`
	ComplianceStatusJSONFile     string     `mapstructure:"compliance_status_json_file"`
	ComplianceSampleReportsDir   string     `mapstructure:"compliance_sample_reports_dir"`
	NumActions                   int        `mapstructure:"num_actions"`
	NumNodes                     int        `mapstructure:"num_nodes"`
	Interval                     int        `mapstructure:"interval"`
	NodeNamePrefix               string     `mapstructure:"node_name_prefix"`
	ChefEnvironment              string     `mapstructure:"chef_environment"`
	RunList                      []string   `mapstructure:"run_list"`
	RunLists                     [][]string `mapstructure:"run_lists"`
	SleepDuration                int        `mapstructure:"sleep_duration"`
	DownloadCookbooks            string     `mapstructure:"download_cookbooks"`
	DownloadCookbooksScaleFactor float64    `mapstructure:"download_cookbooks_scale_factor"`
	DownloadThreads              int        `mapstructure:"download_threads"`
	MaxConcurrentDownloads       int        `mapstructure:"max_concurrent_downloads"`
	APIGetRequests               []string   `mapstructure:"api_get_requests"`
	ChefVersion                  string     `mapstructure:"chef_version"`
	AuthProtocolVersion          string     `mapstructure:"auth_protocol_version"`
	ServerAPIVersion             int        `mapstructure:"server_api_version"`
	ChefServerCreatesClientKey   bool       `mapstructure:"chef_server_creates_client_key"`
	NodeSaveFrequency            float64    `mapstructure:"node_save_frequency"`
	RandomData                   bool       `mapstructure:"random_data"`
	LivenessAgent                bool       `mapstructure:"liveness_agent"`
	EnableReporting              bool       `mapstructure:"enable_reporting"`
	DaysBack                     int        `mapstructure:"days_back"`
	Threads                      int        `mapstructure:"threads"`
	SleepTimeOnFailure           int        `mapstructure:"sleep_time_on_failure"`
	Matrix                       *Matrix    `mapstructure:"matrix"`
	SkipClientCreation           bool       `mapstructure:"skip_client_creation"`
	NodeReplacementRate          float64    `mapstructure:"node_replacement_rate"`

	// Pre-created nodes. NodesFile is the manifest written by `chef-load
	// precreate` and read by `chef-load start`. UsePrecreatedNodes makes start
	// use the manifest at its default location when NodesFile is not set.
	NodesFile            string  `mapstructure:"nodes_file"`
	UsePrecreatedNodes   bool    `mapstructure:"use_precreated_nodes"`
	PrecreateRate        float64 `mapstructure:"precreate_rate"`
	PrecreateConcurrency int     `mapstructure:"precreate_concurrency"`
	PrecreateVerify      bool    `mapstructure:"precreate_verify"`

	// Per-node client keys: see the sample config below.
	PerNodeKeys          bool `mapstructure:"per_node_keys"`
	PerNodeKeysCacheSize int  `mapstructure:"per_node_keys_cache_size"`

	// Policyfile simulation settings.
	// LoadMode controls which API flow nodes simulate:
	//   "legacy"     – traditional run-list/roles/environments (original behavior)
	//   "policyfile" – all nodes use the policyfile API
	//   "mixed"      – a fraction of nodes use policyfile (see PolicyfilePercentage)
	LoadMode             string   `mapstructure:"load_mode"`
	PolicyName           string   `mapstructure:"policy_name"`
	PolicyGroup          string   `mapstructure:"policy_group"`
	Policyfiles          []string `mapstructure:"policyfiles"`
	PolicyfilePercentage float64  `mapstructure:"policyfile_percentage"`

	// Compliance phase simulation settings.
	// EnableCompliancePhase simulates the built-in chef-client compliance phase
	// (Chef Infra Client 17+) by sending an inspec_report message to the data
	// collector at the end of each simulated chef-client run.
	// When false (default), compliance reports are only sent if
	// compliance_status_json_file is set (legacy behavior).
	EnableCompliancePhase bool `mapstructure:"enable_compliance_phase"`
	// CompliancePhasePercentage controls what fraction (0.0–1.0) of simulated
	// nodes run the compliance phase when enable_compliance_phase is true.
	// Use 1.0 to enable it for every node or a smaller value to simulate
	// an environment where only some nodes have the compliance phase configured.
	CompliancePhasePercentage float64 `mapstructure:"compliance_phase_percentage"`
}

func Default() Config {
	return Config{ //nolint:gosec
		RunChefClient:                false,
		LogFile:                      "/var/log/chef-load/chef-load.log",
		ChefServerURL:                "",
		DataCollectorURL:             "",
		DataCollectorToken:           "93a49a4f2482c64126f7b6015e6b0f30284287ee4054ff8807fb63d9cbd1c506", //nolint:gosec
		OhaiJSONFile:                 "",
		ConvergeStatusJSONFile:       "",
		ComplianceStatusJSONFile:     "",
		ComplianceSampleReportsDir:   "",
		NumNodes:                     30,
		Interval:                     30,
		NodeNamePrefix:               "chef-load",
		ChefEnvironment:              "_default",
		RunList:                      make([]string, 0),
		RunLists:                     make([][]string, 0),
		SleepDuration:                0,
		DownloadCookbooks:            "never",
		DownloadCookbooksScaleFactor: 1.0,
		DownloadThreads:              1,
		MaxConcurrentDownloads:       0,
		ChefVersion:                  "19.4.46",
		AuthProtocolVersion:          DefaultAuthProtocolVersion,
		ServerAPIVersion:             DefaultServerAPIVersion,
		NodeSaveFrequency:            1.0,
		ChefServerCreatesClientKey:   false,
		EnableReporting:              false,
		RandomData:                   false,
		LivenessAgent:                false,
		NumActions:                   30,
		DaysBack:                     0,
		Threads:                      3000,
		SleepTimeOnFailure:           5,
		SkipClientCreation:           false,
		NodeReplacementRate:          0.0,
		LoadMode:                     "policyfile",
		PolicyName:                   "",
		PolicyGroup:                  "",
		Policyfiles:                  make([]string, 0),
		PolicyfilePercentage:         0.5,
		PrecreateRate:                100,
		PrecreateConcurrency:         50,
		PrecreateVerify:              true,
		PerNodeKeys:                  false,
		PerNodeKeysCacheSize:         DefaultPerNodeKeysCacheSize,
		EnableCompliancePhase:        false,
		CompliancePhasePercentage:    1.0,
		Matrix: &Matrix{
			Simulation: Simulation{
				Days:          1,
				Nodes:         0,
				MaxScans:      2,
				TotalMaxScans: 2,
				SampleFormat:  "full",
			},
			Samples: Samples{
				Platforms: []Platform{
					{Name: "c5", Profiles: []string{"mylinux-success-1.8.9"}},
					{Name: "c6", Profiles: []string{"cis-centos6-level1-1.1.0-1.4", "ssh-baseline-2.2.0"}},
					{Name: "c7", Profiles: []string{"mylinux-success-1.8.9"}},
					{Name: "d7", Profiles: []string{"apache-baseline-2.0.2"}},
					{Name: "d8", Profiles: []string{"mylinux-failure-minor-5.2.0"}},
					{Name: "d8-2", Profiles: []string{"mylinux-failure-major-5.4.4"}},
					{Name: "f22", Profiles: []string{"linux-baseline-2.2.0", "ssh-baseline-2.2.0",
						"apache-baseline-2.0.2", "mysql-baseline-2.1.0"}},
					{Name: "u12", Profiles: []string{"cis-ubuntu12_04lts-level1-1.1.0-2"}},
					{Name: "u14", Profiles: []string{"mylinux-success-1.8.9"}},
					//{Name: "u18", Profiles: []string{"linux-baseline-2.2.0", "ssh-baseline-2.2.0"}},
					//{Name: "osx17-7", Profiles: []string{"linux-baseline-2.2.0", "ssh-baseline-2.2.0"}},
					//{Name: "csv_breaker", Profiles: []string{"linux-baseline-2.2.0", "ssh-baseline-2.2.0"}},
				},
			},
			Statistics: Statistics{
				Sets: []Set{
					{Nodes: 1, ScanPerDay: 24},
					{Nodes: 10, ScanPerDay: 24},
					{Nodes: 100, ScanPerDay: 24},
					{Nodes: 1000, ScanPerDay: 24},
					{Nodes: 10000, ScanPerDay: 24},
					{Nodes: 10000, ScanPerDay: 96},
				}},
		},
	}
}

func PrintSampleConfig() {
	sampleConfig := `# log_file specifies the location to log API requests
# log_file = "/var/log/chef-load/chef-load.log"

# The chef_server_url, client_name and client_key parameters must be set if you want
# to make API requests to a Chef Server.
#
# chef-load will also automatically attempt to connect to the Chef Server authenticated data collector proxy.
# If you enabled this feature on the Chef Server, Chef Client run data will automatically be forwarded to Automate.
# If you do not have Automate or the feature is disabled on the Chef Server, chef-load will detect this and
# disable data collection.
#
# Be sure to include the organization name
# For example: chef_server_url = "https://chef.example.com/organizations/demo/"
# chef_server_url = ""
#
# The client defined by client_name needs to be an admin user of the Chef Server org.
# client_name = "CLIENT_NAME"
# client_key = "/path/to/CLIENT_NAME.pem"

# The data_collector_url must be set if you want to make API requests directly to an Automate server.
# For example: data_collector_url = "https://automate.example.org/data-collector/v0/"
# data_collector_url = ""

# The Authorization token for the Automate server.
# The following default value is sufficient unless you set your own token in your Automate server.
# data_collector_token = "93a49a4f2482c64126f7b6015e6b0f30284287ee4054ff8807fb63d9cbd1c506"

# Ohai data will be loaded from this file and used for the nodes' automatic attributes.
# See the chef-load README for instructions for creating an ohai JSON file.
# ohai_json_file = "/path/to/example-ohai.json"

# Data from a converge status report will be loaded from this file and used
# for each node's converge status report that is sent to the Automate server.
# See the chef-load README for instructions for creating a converge status JSON file.
# converge_status_json_file = "/path/to/example-converge-status.json"

# Data from a compliance status report will be loaded from this file and used
# for each node's compliance status report that is sent to the Automate server.
# See the chef-load README for instructions for creating a compliance status JSON file.
# compliance_status_json_file = "/path/to/example-compliance-status.json"

# Directory where compliance sample inspec reports live.  Compliance load requires these sample reports
# Use these as templates for creating the loaded reports for the generate action.
# See the chef-load README for instructions for obtaining the samples.
# compliance_sample_reports_dir = "/path/to/sample-data/inspec-reports"

# chef-load will evenly distribute the number of nodes across the desired interval (minutes)
# Examples:
#   30 nodes / 30 minute interval =  1 chef-client run per minute
# 1800 nodes / 30 minute interval = 60 chef-client runs per minute
# num_nodes = 30
# interval = 30

# During the same interval of time, generate and submit this number of Chef actions
# Ignored if data_collector_url is not set.
# num_actions = 30

# This prefix will go at the beginning of each node name.
# This enables running multiple instances of chef-load without affecting each others' nodes
# For example, a value of "chef-load" will result in nodes named "chef-load-0", "chef-load-1", ...
# node_name_prefix = "chef-load"

# Chef environment used for each node
# chef_environment = "_default"

# run_list is the run list used for each node. It should be a list of strings.
# For example: run_list = [ "role[role_name]", "recipe_name", "recipe[different_recipe_name@1.0.0]" ]
# The default value is an empty run_list.
# run_list = [ ]

# Alternatively, you can provide several run lists which will be chosen randomly on each run.
# TODO future - allow weighting to determine frequency of each run list
# If this value is provided, run_list is ignored.
# This is an array of an array of strings. For example:
# run_lists = [ [ "role[role_name]", "recipe_name"],  [ "role[role_name_1]", "role[role_name_2] " ] ]
# The default value is empty

# run_lists = [ ]

# sleep_duration is an optional setting that is available to provide a delay to simulate
# the amount of time a Chef Client takes actually converging all of the run list's resources.
# sleep_duration is measured in seconds
# sleep_duration = 0

# days_back is an optional setting that allows the load of historical data. When provided, the tool
# will use this value to load the data from today to the provided day back.
# days_back = 30

# download_cookbooks controls which chef-client runs download cookbook files.
# Options are: "never", "first", "always"
#
#   never   no run downloads files.
#   first   like a real chef-client with a cookbook cache: a node downloads every file of a
#           cookbook version the first time it runs it, and nothing on later runs while the
#           version is unchanged. A new cookbook version is downloaded again. The cache is
#           in memory (16 bytes per cookbook per node), lives as long as chef-load runs and is
#           dropped with a node replaced by node_replacement_rate. It also applies to nodes
#           of a nodes file, and to both legacy and policyfile nodes.
#   always  every run downloads, as if the cache were always empty (stress mode).
#
# Downloading cookbooks can significantly increase the number of API requests that chef-load
# makes depending on the run_list. If you aren't concerned with simulating the download of cookbook files
# then the recommendation is to use "never" or "first".
#
# download_cookbooks = "never"

# What percent of required cookbook files will be downloaded on each run
# For example if there are 10 cookbooks in the run list and scale factor is 0.1,
# on average one tenth of the files will be downloaded per run. If download_cookbooks == "first",
# then this is ignored and all files of a cookbook not yet synced are downloaded.
#
# download_cookbooks_scale_factor = 1.0

# download_threads is how many cookbook files one run downloads at the same time.
# chef-client downloads with 10 threads (cookbook_sync_threads); the default of 1
# downloads one file after the other.
#
# download_threads = 1

# max_concurrent_downloads caps cookbook file downloads in flight across all simulated
# runs, so a large fleet cannot open an unbounded number of connections from the load
# generator. 0 means no cap.
#
# max_concurrent_downloads = 0

# api_get_requests is an optional list of API GET requests that are made during the chef-client run.
# This is used to simulate the API requests that the cookbooks would make.
# For example, it can make Chef Search or data bag item requests.
# The values can be either full URLs that include the chef_server_url portion or just the portion of
# the URL that comes after the chef_server_url.
# For example, to make a Chef Search API request that searches for all nodes you can use either of the
# following values:
#
# "https://chef.example.com/organizations/orgname/search/node?q=*%253A*&sort=X_CHEF_id_CHEF_X%20asc&start=0"
# or
# "search/node?q=*%253A*&sort=X_CHEF_id_CHEF_X%20asc&start=0"
#
# api_get_requests = [ ]

# chef_version sets the value of the X-Chef-Version HTTP header in API requests sent to the Chef Server.
# This value represents the version of the Chef Client making the API requests. The default is "19.4.46"
# chef_version = "19.4.46"

# auth_protocol_version is the Chef request signing protocol: "1.0", "1.1" or "1.3". Real chef-client
# defaults to "1.1" (1.3 is only used with FIPS or ssh-agent signing). The default is "1.1"
# auth_protocol_version = "1.1"

# server_api_version sets the X-Ops-Server-API-Version HTTP header: 0, 1 or 2. Chef Infra Client 19 uses 2.
# With 2 the Chef Server returns cookbook file lists only in "all_files". The default is 2
# server_api_version = 2

# Ever since Chef Client 12.x was released the default behavior has been for the Chef Client to create its
# own client key locally and then upload the public side to the Chef Server when it creates the client object.
# chef-load simulates this behavior. However, if you want chef-load to ask the Chef Server to create a client key
# when the client object is created then set chef_server_creates_client_key to true.
# chef_server_creates_client_key = false

# Specify how often to save nodes at the end of the chef client run.
# 0.0 is never, 1.0 is always, and a number in between represents the percent of runs
# which will save the node.
# node_save_frequency = 1.0

# When true, clients are not created for new nodes. If this is true, node_replacement_rate
# is ignored.
# skip_client_creation = false

# Frequency with which old nodes are no longer used and new nodes (and clients)
# are generated.  Value is probability with 0.0 being never, and 1.0
# which will force every chef-client run to be from a new node/client.

# node_replacement_rate = 0.0

# Pre-creating nodes: "chef-load precreate" creates num_nodes clients and nodes on the
# Chef Server at a controlled pace and records them in a nodes file. "chef-load start"
# then simulates chef-client runs from those existing nodes instead of creating new ones.
#
# nodes_file is the nodes file written by "chef-load precreate" and read by "chef-load start".
# When it is not set, the file is "<node_name_prefix>-nodes.jsonl" in the same directory as
# this config file. "chef-load start" only uses a nodes file when nodes_file is set or
# use_precreated_nodes is true.
# nodes_file = "/path/to/chef-load-nodes.jsonl"
# use_precreated_nodes = false

# Maximum number of nodes "chef-load precreate" creates per second (0 = unlimited). The rate
# is automatically reduced while the server returns errors or throttles requests.
# precreate_rate = 100

# Maximum number of nodes "chef-load precreate" works on at the same time.
# precreate_concurrency = 50

# When true, "chef-load precreate" checks the server (GET) for each client and node first and
# only creates what is missing. Set to false to skip the checks on a new, empty organization.
# precreate_verify = true

# When true, every precreated node signs its requests with its own client key (and
# X-Ops-UserId = the node name) instead of client_name/client_key. "chef-load precreate" then
# asks the Chef Server to generate each client's key (create_key, whatever
# chef_server_creates_client_key says) and stores the private key in the nodes file, about
# 1.6 KB per node. THE NODES FILE THEN HOLDS PRIVATE KEYS (it is written with mode 0600): treat it
# as a secret and never commit it. "chef-load start" requires a nodes file and stops when a node
# has no key (for example its client already existed on the server: delete that client and run
# precreate again). Off by default; has no effect on "generate".
# per_node_keys = false

# Number of parsed node keys "chef-load start" keeps in memory when per_node_keys is true
# (least recently used are dropped and re-read from the nodes file on demand). Each parsed
# key costs a few KB, so the default of 1024 keeps memory small even for 100,000 nodes.
# per_node_keys_cache_size = 1024

# load_mode controls which chef-client API flow is simulated for each node.
# Options are:
#   "legacy"     - traditional run-list/roles/environments-based chef-client run (original behavior)
#   "policyfile" - all nodes use the policyfile API (policy_groups/<group>/policies/<name>)
#   "mixed"      - a fraction of nodes (policyfile_percentage) use the policyfile API;
#                  the remainder use the traditional run-list/roles/environments flow
# load_mode = "policyfile"

# policy_name is the name of the policyfile policy to simulate.
# Required when load_mode is "policyfile" or "mixed", run_chef_client is true,
# and policyfiles is empty.
# policy_name = ""

# policy_group is the policy group to use when fetching the policyfile from the
# Chef Server (GET policy_groups/<group>/policies/<name>).
# Required when load_mode is "policyfile" or "mixed" and run_chef_client is true.
# When policyfiles is set, all listed policy names are fetched from this group.
# policy_group = ""

# policyfiles is an optional list of policy names. When provided, each simulated
# chef-client run randomly picks one name from the list — all nodes use the same
# policy_group. This mirrors how run_lists works for legacy nodes and is useful
# when your fleet runs several different policies within the same policy group.
# If this value is non-empty, policy_name is ignored.
# All listed policies must exist in the configured policy_group on the Chef Server.
#
# policyfiles = [ "base", "webserver", "database" ]

# policyfile_percentage sets what fraction (0.0-1.0) of simulated nodes use the
# policyfile API when load_mode = "mixed". Nodes are assigned deterministically
# so that exactly this fraction of the node pool runs the policyfile flow.
# Ignored when load_mode is "legacy" or "policyfile".
# policyfile_percentage = 0.5

# enable_compliance_phase simulates the built-in compliance phase introduced in
# Chef Infra Client 17+. When true, an inspec_report message is sent to the
# data collector at the end of each simulated chef-client run, linked to the
# CCR via run_uuid (matching actual chef-client behavior).
# If compliance_status_json_file is set, that file's content is used as the
# report body; otherwise a minimal synthetic report is sent representing a node
# with no InSpec profiles configured.
# enable_compliance_phase = false

# compliance_phase_percentage controls what fraction (0.0-1.0) of simulated
# nodes run the compliance phase when enable_compliance_phase is true.
# Set to 1.0 (default) to enable compliance on all nodes, or a smaller value
# to model an environment where only a subset of nodes have profiles assigned.
# compliance_phase_percentage = 1.0

# Send data to the Chef server's Reporting service
# enable_reporting = false

# Generate Random Data
# random_data = true

# Generate Liveness Agent Data
# liveness_agent = true

# Matrix settings for Compliance Generation.  This is to ensure a diversity of nodes/scan/profiles
# for compliance data. This only applied when running in "this day back" or "generate" mode.
# In the future, it would be great if we could harmonize this with the converge nodes so that
# we will have consistancy between that which is ingested between the two
[matrix]
   #The samples listed in this section (matrix.samples), specify the profiles that each individual node will have included in their respective scans.
  [matrix.samples]
    [[matrix.samples.platforms]]
    name = "c5"
    target = "ssh://root@0.0.0.0:11032"
    profiles = [
      "mylinux-success-1.8.9"
    ]

    [[matrix.samples.platforms]]
    name = "c6"
    target = "ssh://root@0.0.0.0:11024"
    profiles = [
      "cis-centos6-level1-1.1.0-1.4",
      "ssh-baseline-2.2.0"
    ]

    [[matrix.samples.platforms]]
    name = "c7"
    target = "ssh://root@0.0.0.0:11025"
    profiles = [
      "mylinux-success-1.8.9"
    ]

    [[matrix.samples.platforms]]
    name = "d7"
    target = "ssh://root@0.0.0.0:11029"
    profiles = [
      "apache-baseline-1.0.2"
    ]

    [[matrix.samples.platforms]]
    name = "d8"
    target = "ssh://root@0.0.0.0:11028"
    profiles = [
      "mylinux-failure-minor-5.2.0"
    ]

    [[matrix.samples.platforms]]
    name = "d8-2"
    target = "ssh://root@0.0.0.0:11028"
    profiles = [
      "mylinux-failure-major-5.4.4"
    ]

    [[matrix.samples.platforms]]
    name = "f22"
    target = "ssh://root@0.0.0.0:11026"
    profiles = [
      "linux-baseline-2.2.0",
      "ssh-baseline-2.2.0",
      "apache-baseline-2.0.2",
      "mysql-baseline-2.1.0"
    ]

    [[matrix.samples.platforms]]
    name = "u12"
    target = "ssh://root@0.0.0.0:11022"
    profiles = [
      "cis-ubuntu12_04lts-level1-1.1.0-2"
    ]

    [[matrix.samples.platforms]]
    name = "u14"
    target = "ssh://root@0.0.0.0:11031"
    profiles = [
      "mylinux-success-1.8.9"
    ]

    [[matrix.samples.platforms]]
    name = "u18"
    target = "ssh://root@0.0.0.0:11033"
    profiles = [
      "linux-baseline-2.2.0",
      "ssh-baseline-2.2.0"
    ]

  [matrix.simulation]
  days = 10
  nodes = 50
  max_scans = 2
  total_max_scans = 1000000
  sample_format = "full"

  [matrix.statistics]

    [[matrix.statistics.sets]]
    nodes = 10
    scan_per_day = 1

    [[matrix.statistics.sets]]
    nodes = 10
    scan_per_day = 24

    [[matrix.statistics.sets]]
    nodes = 100
    scan_per_day = 1

    [[matrix.statistics.sets]]
    nodes = 100
    scan_per_day = 24

    [[matrix.statistics.sets]]
    nodes = 1000
    scan_per_day = 1

    [[matrix.statistics.sets]]
    nodes = 1000
    scan_per_day = 24

    [[matrix.statistics.sets]]
    nodes = 10000
    scan_per_day = 1

    [[matrix.statistics.sets]]
    nodes = 10000
    scan_per_day = 24

    [[matrix.statistics.sets]]
    nodes = 10000
    scan_per_day = 96
`
	fmt.Print(sampleConfig)
}
