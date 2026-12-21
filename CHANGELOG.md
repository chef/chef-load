# chef-load Change Log

## Unreleased

* Add `chef-load precreate` to create clients and nodes ahead of time at a controlled, adaptive rate (`--rate`, `--concurrency`, `--verify`), resumable, writing a JSON Lines nodes file
* Add `chef-load start --nodes_file` / `--use_precreated_nodes` to run sustained load from precreated nodes (no client or node creation, policy or run list taken from the file)
* `precreate` retries transient 403 responses (returned by an overloaded Chef Server) and fails fast on a persistent one
* Add tests for the `commands` package, including end-to-end `precreate` and `start --use_precreated_nodes` runs against a fake Chef Server
* Name generated nodes zero-based (`<prefix>-0`) in `generate` and the liveness agent, matching `start`
* Share one HTTP client and connection pool across all simulated runs and cache sample JSON files, instead of building a new client and re-reading files on every run
* Check errors for API client creation, private key reads and request creation instead of continuing with an empty key or nil client
* Collapse `clients/<prefix>-N` in the API request profile like `nodes/<prefix>-N`
* Update Go to 1.27.4 and all dependencies to their latest versions; `vendor/` is no longer tracked in git
* `habitat/plan.sh` has no Go or glibc dependency: it downloads the official Go toolchain that `go.mod` asks for (checked against its published SHA-256), resolves build dependencies from `base-2025`, sets a build environment for downloaded modules and pins `GOTOOLCHAIN=local`; the Habitat service can set `nodes_file` and `use_precreated_nodes`
* Release binaries now report the release version: the build stamped it through the pre-`/v4` module path, which was silently ignored, so they would have reported `4.0.0`. The release workflow now checks the version, and `make bin VERSION=x.y.z` stamps it too
* release-please now also updates `pkg_version` in `habitat/plan.sh`

## [4.1.0](https://github.com/chef/chef-load/compare/v4.0.0...v4.1.0) (2026-12-21)


### Features

* add `chef-load precreate` and run `start` from precreated nodes ([96b6bca](https://github.com/chef/chef-load/commit/96b6bca068c701a62205523e7eb0c374b05208ac))
* Add GHA testing ([b458a9b](https://github.com/chef/chef-load/commit/b458a9b79fb41c712db5197b9aee43a694a06daf))
* Add precreate: pre-create nodes, then run start from them; update Go and modules ([eced71f](https://github.com/chef/chef-load/commit/eced71fbd2292e7d2b0a56787449f061efc9c1bf))
* log scheduler statistics every 15 seconds ([4b366bb](https://github.com/chef/chef-load/commit/4b366bbb5233f35ec69e0a0f9a3992afb0ea1d10))
* log scheduler statistics every 15 seconds ([71a3373](https://github.com/chef/chef-load/commit/71a3373a7f4613656988382215e403aa33cc1e06))


### Bug Fixes

* policyfile support with grouping of output based on endpoints ([c2f26cd](https://github.com/chef/chef-load/commit/c2f26cd4880aab62626b76b7e60f4d0b1be5b6f1))

## 4.0.0 (2026-04-09)

4.0.0 is the first tagged release since 3.0.0 and includes all changes made in between.

* Add policyfile load mode (`load_mode`, `policy_name`, `policy_group`, `policyfiles`, `policyfile_percentage`)
* Add simulation of the chef-client compliance phase (`enable_compliance_phase`, `compliance_phase_percentage`)
* Fix Automate UUID generation when `skip_client_creation` is used
* Add the `start`, `generate`, `init` and `version` sub-commands
* Add Chef Actions and liveness agent data, and a compliance report generator
* Add loading of historical data (`days_back`, `threads`, `sleep_time_on_failure`) with the `generate` command
* Add `node_replacement_rate`, `skip_client_creation`, `run_lists`, `api_get_requests` and tag generation
* Add a Habitat plan and Expeditor build pipeline; build with Go modules and vendored dependencies
* Update Go to 1.24

## 3.0.0 (2017-08-31)

* Make chef-load a blind load tester; gracefully ignore API errors; issue #12
* Log all API requests to a file
* Print start and stop output
* Stop printing error output for API requests
* Stop printing run_started and run_finished output
* Improve error handling
* Print profile of API requests before shutting down chef-load and when USR1 signal is received
* Add -profile-logs option to parse chef-load logs and print profile of API requests
* Fix chef_server_url regression issue #13

## 2.2.0 (2017-08-15)

* Make it configurable whether or not the Chef Server creates client keys
* Make the Chef Client version configurable
* Improve API request error handling

## 2.1.0 (2017-07-26)

* Send data-collector data through Chef Server if it's available
* http.Response handling improvements
* Improve apiRequest capabilities and use it whenever possible
* Make sure the node object's chef environment is set to chef-load's value
* Correct the order of some Chef Client API requests
* Use the default run list if a role doesn't have an environment specific run list

## 2.0.0 (2017-07-18)

* Add habitat plan (thanks @smith!)
* Use number of nodes and interval instead of runs/minute and interval as parameters
* Create client object during first chef client run (thanks @nsdavidson!)
* Add Apache License and Copyright info

## 1.0.0 (2017-06-21)

* Remove the bootstrap process
* Set each node's essential normal attributes
* Fix end_time format for compliance status report
* Redesign how API load is defined.
* Refactor when expandedRunList is calculated in data-collector mode
* Ensure run_list and expanded_run_list are properly set for converge status report
* Use FQDN for converge status report's chef_server_fqdn instead of the full URL
* If complianceJSON is empty don't send compliance status to Automate server
* Set compliance status report's `type` field to `inspec_report`
* Delete top level `controls` key if it exists in compliance status report
* Start numbering nodes at 1 instead of 0
* Add ability to set prefix at command line
* Overhaul the config file to simplify and provide clarity
* Minor change to output
* Add timestamps to output

## 0.5.0 (2017-06-20)

* read complete http response when making API requests
* Update data_collector message_version to 1.1.0
* Use organization_name field in data_collector messages
* Add ability to use converge status JSON for data collector resources field
* Send compliance status report to data collector
* Set default values for essential automatic attributes

## 0.4.0 (2016-10-24)

* Add option to set the node's chef_environment
* Improve run_list handling and cookbook dependency solving
* Add enable_reporting config option
* Add ability to apply load to an Automate server's data-collector API endpoint
* Add a mode option to choose between "chef-client" and "data-collector" modes

## 0.3.0 (2016-07-11)

* Add API requests to /reports endpoint

## 0.2.0 (2016-07-10)

* Add splay
* Add bootstrap_nodes_concurrency throttle setting
* Use ohai json file for automatic attributes ([juozasg](https://github.com/juozasg))
* Update ohai_time in node's automatic attributes ([stevendanna](https://github.com/stevendanna))
* Fail early if config.ClientKey isn't readable ([stevendanna](https://github.com/stevendanna))

## 0.1.1 (2015-12-10)

* Make Interval work when Runs is set to 0

## 0.1.0 (2015-12-10)

* Initial release of chef-load
