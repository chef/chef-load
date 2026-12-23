# chef-load

## Description

chef-load is a tool that simulates Chef Client API load on a [Chef Server](https://www.chef.io/chef/) and/or a [Chef Automate server](https://www.chef.io/automate/).

It is designed to be easy to use yet powerfully flexible and accurate in its simulation of the chef-client run.

It supports three load modes:

* **`policyfile`** (default) — all nodes follow the policyfile API flow (`GET policy_groups/<group>/policies/<name>` / `GET cookbook_artifacts/<name>/<identifier>`), matching Chef Infra Client runs with `PolicyName`/`PolicyGroup` set.
* **`legacy`** — all nodes follow the traditional run-list/roles/environments flow (original behaviour).
* **`mixed`** — a configurable fraction of nodes use the policyfile flow; the remainder use the legacy flow.

It works well at this point but there is always room for improvement so please provide feedback.

## Considerations when applying high load

chef-load will periodically resolve hostnames for the API requests. It is recommended that the
hostnames and their IP addresses are put in the system's `/etc/hosts` file so chef-load does not
need to make DNS requests.

Make sure the maximum number of open file descriptors is set to `unlimited`. This can either be done in chef-load's systemd service file as shown below or you can follow instructions in [this link](https://www.cyberciti.biz/faq/linux-increase-the-maximum-number-of-open-files/).

## Installation & Setup

### Download prebuilt binary

Prebuilt chef-load binary files are available on chef-load's "Releases" page.

<https://github.com/chef/chef-load/releases>

Each release has archives for Linux (amd64, arm64), macOS (arm64) and Windows (amd64, arm64), named
`chef-load_vX.Y.Z_<os>_<arch>.tar.gz` (`.zip` on Windows), and a `chef-load_vX.Y.Z_checksums.txt` file with their SHA-256 sums.

### Install via Habitat

Follow these steps to install the latest version of chef-load from the habitat depot in the `chef` origin:

1. Install Habitat: <https://www.habitat.sh/docs/install-habitat/>

2. Install and link chef-load binary

```bash
hab pkg install chef/chef-load
hab pkg binlink chef/chef-load chef-load
```

The package is published for x86_64-linux, aarch64-linux, aarch64-darwin, x86_64-windows and aarch64-windows (built by a GitHub Actions workflow), to the `unstable` and `base-2025` channels. Use `--channel base-2025` to install from it.

### Install onto AWS EC2 with Habitat

Follow these steps to install onto EC2, the latest version of chef-load from the habitat depot in the `chef` origin:

1. From the root of chef-load, run: `vagrant up; vagrant ssh;`

2. Install and link chef-load binary

```bash
hab pkg install chef/chef-load
hab pkg binlink chef/chef-load chef-load
```

### Generate a chef-load configuration file

The configuration file uses [TOML syntax](https://github.com/toml-lang/toml) and documents a lot of the flexibility of chef-load so please read it.

```bash
chef-load init > chef-load.toml
```

chef-load logs all API requests in the file specified by the `log_file` setting in the config file. The default value is `/var/log/chef-load/chef-load.log`.

Every 15 seconds chef-load also writes a scheduler statistics line (`"msg":"Load stats"`) to the same file, so a reader can tell whether the configured load was actually generated and, if not, why:

| Field | Meaning |
| --- | --- |
| `dispatched` / `runs_ended` | chef-client runs started / returned in the period |
| `in_flight` / `in_flight_max` | runs in progress at the end of the period / at most (capped at `num_nodes`) |
| `busy_timeouts` | 100 ms waits without a free node slot ("All clients busy") |
| `slot_wait_seconds` | time the scheduler waited for a free node slot: every node's previous run was still in progress (slow server or network) |
| `sleeps` / `sleep_requested_seconds` / `sleep_overshoot_seconds` / `sleep_overshoot_max_ms` | pacing sleeps, the time asked for and how much they overran: a large overrun means the load host is starved of CPU |
| `period_seconds`, `num_nodes`, `target_per_min`, `stats_version` | period length, configuration, format version (1) |
| `host`, `version` | host name and chef-load version (the VERSION constant plus `+<git sha>[-dirty]` for VCS builds, or the module pseudo-version when chef-load is a dependency; also on `Run ended` lines, not on request lines) |
| `final` | `true` only on the line flushed for the partial period when chef-load receives SIGTERM/SIGINT |

Each `"API Request"` line has `node_name`, `method`, `url`, `status_code` (999 = no response), `request_time_seconds` (full precision), `phase` (`enroll` for the requests that create a new node's client and node objects, otherwise `run`), `request_bytes`, `response_bytes` (-1 = unknown) and, for failures, `error` and `error_class` (`timeout`, `refused`, `tls`, `reset`, `dns`, `other`). Non-2xx responses add `response_body_excerpt` (at most 200 characters). Timestamps are RFC 3339 with nanoseconds. Data collector request lines have the same fields; the `x-data-collector-token` header value is logged as `REDACTED`. Query strings and fragments are removed from every logged URL, including URLs inside `error` text, because presigned download links (`X-Amz-Signature=...`) are bearer credentials; a request line whose URL lost a query string has `query_redacted` `true`. The request itself is sent unchanged.

When a simulated chef-client run returns, a `"msg":"Run ended"` line reports `node_name`, `run_uuid`, `first_run`, `duration_seconds`, `requests`, `non_2xx`, `api_non_2xx`, `data_collector_non_2xx` and `outcome`. `api_non_2xx` counts Chef Server requests answered with a non-2xx status and `data_collector_non_2xx` the same for data collector requests; `non_2xx` is their sum. `outcome` is `success`, `failure` or `aborted`: it is `failure` only when `api_non_2xx` is above zero (the expected 404 for a node that does not exist yet is not counted), so data collector failures alone leave it `success`.

`error_class` (`timeout`, `refused`, `tls`, `reset`, `dns` or `other`) is set on a request line only for transport errors, when no HTTP response was received. A non-2xx HTTP response has no `error_class`; read `status_code` and `response_body_excerpt` instead (`error` still carries the message).

Every request to the Chef Server and the data collector has an overall timeout of `request_timeout_seconds` (default 60, `0` disables it); a request that exceeds it is logged with `status_code` 999 and `error_class` `timeout`. The "All clients busy" message is written to stdout with a timestamp and as a `warning`-level line to `log_file`.

Lines with other `msg` values than `"API Request"` should be skipped by readers that count requests.

Make sure `chef-load.toml` has appropriate settings for applying load to your Chef Server,
Automate Server or both.

#### Policyfile settings

When `load_mode` is `"policyfile"` or `"mixed"`, set the target policy:

```toml
load_mode    = "policyfile"
policy_name  = "base"
policy_group = "production"
```

To simulate a fleet spread across multiple policies within the same policy group, use the `policyfiles` list instead of `policy_name`. Each simulated chef-client run randomly picks one name from the list — all nodes share the same `policy_group`. This mirrors how `run_lists` works for legacy nodes. All listed policies must exist in the configured `policy_group` on the Chef Server.

```toml
load_mode    = "policyfile"
policy_group = "production"
policyfiles  = [ "base", "webserver", "database" ]
```

When `policyfiles` is non-empty, `policy_name` is ignored.

For `"mixed"` mode, `policyfile_percentage` (default `0.5`) controls what fraction of simulated nodes use the policyfile API. Nodes are assigned deterministically by node number so the split is stable across runs.

```toml
load_mode             = "mixed"
policy_name           = "base"
policy_group          = "production"
policyfile_percentage = 0.3   # 30% policyfile, 70% legacy
```

`policyfiles` works in `"mixed"` mode too — policyfile-assigned nodes will pick a policy name randomly from the list while legacy-assigned nodes continue to use `run_list`/`run_lists`.

#### Compliance phase simulation

chef-load can simulate the built-in compliance phase introduced in Chef Infra Client 17+. When enabled, an `inspec_report` message is sent to the data collector at the end of each simulated chef-client run, linked to the run via `run_uuid` (matching actual chef-client behaviour).

```toml
enable_compliance_phase    = true
compliance_phase_percentage = 1.0  # fraction of nodes that report compliance
```

If `compliance_status_json_file` is set, that file's content is used as the report body. Otherwise a minimal synthetic report is sent representing a node with no InSpec profiles configured.

#### Chef API client

The client defined by "client_name" in the chef-load configuration file needs to be an admin user of the Chef Server organization.

## Continuous load of nodes, actions and reports

Run chef-load using only the configuration file.

```bash
chef-load start --config chef-load.toml
```

You can override the load mode and policyfile settings on the command line:

```bash
# policyfile mode (default)
chef-load start --config chef-load.toml --load_mode policyfile --policy_name base --policy_group production

# legacy (run-list/roles/environments) mode
chef-load start --config chef-load.toml --load_mode legacy

# mixed mode — 40% policyfile, 60% legacy
chef-load start --config chef-load.toml --load_mode mixed --policy_name base --policy_group production --policyfile_percentage 0.4
```

Enable compliance phase simulation:

```bash
chef-load start --config chef-load.toml --enable_compliance_phase --compliance_phase_percentage 0.5
```

You can use the `--node_name_prefix` command line option to set the prefix for the node names. This
enables easily running multiple instances of chef-load without affecting each others' nodes.
For example, a value of "chef-load" will result in nodes named "chef-load-0", "chef-load-1", etc.
Every command (`start`, `generate`, `precreate`) uses the same zero-based naming, so one prefix always refers to the same set of nodes.

```bash
chef-load start --config chef-load.toml --node_name_prefix chef-load-a

# in another terminal you can run the following to create another instance of chef-load
chef-load start --config chef-load.toml --node_name_prefix chef-load-b
```

You can set the number of nodes and/or actions using the `--nodes` and `--actions` command line options, as well as the interval using
the `--interval` command line option. This is useful for quickly adjusting the load without modifying the configuration file.

chef-load will evenly distribute the number of nodes and/or actions across the desired interval (minutes).

Examples:

* 1800 nodes & 600 actions / 30 minute interval = 60 chef-client runs & 20 actions per minute
* 1800 nodes & 600 actions / 60 minute interval = 30 chef-client runs & 10 actions per minute

```bash
chef-load start --config chef-load.toml --nodes 1800 --actions 500
```

```bash
chef-load start --config chef-load.toml --nodes 1800 --actions 500 --interval 60
```

_NOTE: Every chef-client run will automatically trigger a node update action, plus the specified actions._

### Example chef-load systemd service file

Here is a working example of a systemd service file for chef-load. Notice that it is able to set `LimitNOFILE` to unlimited to avoid running out of file descriptors.

```ini
[Unit]
Description=Chef load testing tool
After=network.target

[Service]
ExecStart=/home/centos/chef-load start --config /home/centos/chef_load.toml
Type=simple
PIDFile=/tmp/chef_load.pid
Restart=always
ExecReload=/bin/kill -HUP $MAINPID
KillMode=process
Restart=on-failure
LimitNOFILE=infinity

[Install]
WantedBy=default.target
```

## API Request Profile

chef-load prints an API request profile when it receives a `USR1` signal and when it is terminated.

The URLs shown in the profile differ by load mode. In **policyfile** mode you will see requests like:

```text
GET  /organizations/<org>/policy_groups/<group>/policies/<name>
GET  /organizations/<org>/cookbook_artifacts/<name>/<identifier>
POST /data-collector/v0/   (run_start, run_converge, and optionally inspec_report)
```

In **legacy** mode the profile looks like the example below (roles, environments, cookbook_versions).

```text
root@ip-172-31-17-147:~# ./chef-load start --config chef-load.toml --nodes 60 --interval 1 --node_name_prefix foo
2017-08-30T20:25:37Z Starting chef-load with 60 nodes distributed evenly across a 1 minute interval
2017-08-30T20:25:37Z All API requests will be logged in /var/log/chef-load/chef-load.log
2017-08-30T20:25:44Z Received Signal: USR1
2017-08-30T20:25:44Z Printing profile of API requests
Total API Requests: 616
% of Total | Subtotal | Status | Method | URL
2.27         14         204      POST     https://automate.lxc/data-collector/v0/
1.14         7          409      POST     https://chef.lxc/organizations/demo/clients
1.14         7          200      GET      https://chef.lxc/organizations/demo/environments/_default
1.14         7          200      POST     https://chef.lxc/organizations/demo/environments/_default/cookbook_versions
1.14         7          200      GET      https://chef.lxc/organizations/demo/nodes/foo-<N>
1.14         7          200      PUT      https://chef.lxc/organizations/demo/nodes/foo-<N>
1.14         7          404      GET      https://chef.lxc/organizations/demo/roles/chef-client
90.91        560        200      GET      https://chef.lxc:443/bookshelf/<...>
^C
2017-08-30T20:25:50Z Received Signal: INT
2017-08-30T20:25:50Z Printing profile of API requests
Total API Requests: 1149
% of Total | Subtotal | Status | Method | URL
2.35         27         204      POST     https://automate.lxc/data-collector/v0/
1.22         14         409      POST     https://chef.lxc/organizations/demo/clients
1.22         14         200      GET      https://chef.lxc/organizations/demo/environments/_default
1.13         13         200      POST     https://chef.lxc/organizations/demo/environments/_default/cookbook_versions
1.22         14         200      GET      https://chef.lxc/organizations/demo/nodes/foo-<N>
1.13         13         200      PUT      https://chef.lxc/organizations/demo/nodes/foo-<N>
1.22         14         404      GET      https://chef.lxc/organizations/demo/roles/chef-client
90.51        1040       200      GET      https://chef.lxc:443/bookshelf/<...>
2017-08-30T20:25:50Z Stopping chef-load
```

The `-profile-logs` option will read the specified chef-load log files and print an API request profile. If chef-load receives a `USR1` signal or is terminated before it finishes reading the log files then it will print an API request profile for the data that it read up to that point in time.

```text
root@ip-172-31-17-147:~# ./chef-load start --profile-logs  /var/log/chef-load/*
2017-08-31T15:04:42Z Reading log file /var/log/chef-load/chef-load.log
2017-08-31T15:04:43Z Reading log file /var/log/chef-load/chef-load.log.1
2017-08-31T15:04:43Z Reading log file /var/log/chef-load/chef-load.log.2
2017-08-31T15:04:43Z Reading log file /var/log/chef-load/chef-load.log.3
2017-08-31T15:04:43Z Received Signal: USR1
2017-08-31T15:04:43Z Printing profile of API requests
Total API Requests: 31478
% of Total | Subtotal | Status | Method | URL
2.55         804        204      POST     https://automate.lxc/data-collector/v0/
0.04         12         201      POST     https://chef.lxc/organizations/demo/clients
1.05         330        409      POST     https://chef.lxc/organizations/demo/clients
1.16         366        200      GET      https://chef.lxc/organizations/demo/environments/_default
1.16         365        200      POST     https://chef.lxc/organizations/demo/environments/_default/cookbook_versions
0.04         12         201      POST     https://chef.lxc/organizations/demo/nodes
1.12         354        200      GET      https://chef.lxc/organizations/demo/nodes/bar-12-<N>
0.04         12         404      GET      https://chef.lxc/organizations/demo/nodes/bar-12-<N>
1.11         348        200      PUT      https://chef.lxc/organizations/demo/nodes/bar-12-<N>
1.16         366        404      GET      https://chef.lxc/organizations/demo/roles/chef-client
90.57        28509      200      GET      https://chef.lxc:443/bookshelf/<...>
2017-08-31T15:04:43Z Reading log file /var/log/chef-load/chef-load.log.4
2017-08-31T15:04:44Z Reading log file /var/log/chef-load/chef-load.log.5
2017-08-31T15:04:44Z Reading log file /var/log/chef-load/chef-load.log.6
2017-08-31T15:04:44Z Printing profile of API requests
Total API Requests: 59128
% of Total | Subtotal | Status | Method | URL
2.56         1516       204      POST     https://automate.lxc/data-collector/v0/
0.03         20         201      POST     https://chef.lxc/organizations/demo/clients
1.08         641        409      POST     https://chef.lxc/organizations/demo/clients
1.16         685        200      GET      https://chef.lxc/organizations/demo/environments/_default
1.16         684        200      POST     https://chef.lxc/organizations/demo/environments/_default/cookbook_versions
0.03         20         201      POST     https://chef.lxc/organizations/demo/nodes
1.12         665        200      GET      https://chef.lxc/organizations/demo/nodes/bar-12-<N>
0.03         20         404      GET      https://chef.lxc/organizations/demo/nodes/bar-12-<N>
1.10         651        200      PUT      https://chef.lxc/organizations/demo/nodes/bar-12-<N>
1.16         685        404      GET      https://chef.lxc/organizations/demo/roles/chef-client
90.55        53541      200      GET      https://chef.lxc:443/bookshelf/<...>
```

## Using sample JSON data files

chef-load is able to use files containing ohai, converge status and compliance status data captured from real nodes. This helps by simulating more accurate API payloads.

chef-load's configuration file has the following settings to specify the path to sample data files.

* ohai_json_file
* converge_status_json_file
* compliance_status_json_file — also used as the body of `inspec_report` messages when `enable_compliance_phase = true`
* compliance_sample_reports_dir

The chef-load GitHub repo's ["sample-data" directory](https://github.com/jeremiahsnapp/chef-load/tree/master/sample-data) has a file for each type of data that can be used.

### Get the compliance sample inspec reports

The samples are located in the chef-load GitHub repo listed above inside of a subdirectory named "inspec-reports". These are currently used for the generate action (back filling dates)

### Create your own sample ohai JSON file

An ohai JSON file can be created by running "ohai > example-ohai.json".

### Create sample compliance status JSON file

A compliance status JSON file can be created by adding the "json-file" reporter to a node's "audit" cookbook's attribute. The next Chef Client run will save the compliance status report in the "/var/chef/cache/cookbooks/audit/" directory.

Alternatively, you can simply run the "inspec exec" command along with the "--format json" option to execute inspec profiles against a node. The resultant JSON file can be used with the compliance_status_json_file chef-load option.

### Create sample converge status JSON file

You can copy the following code to a file named capture-converge-status.rb in any cookbook's "libraries" directory and it will cause the next Chef Client run to save the converge status JSON data to "/tmp/converge-status.json" on the node. Once you capture the data you can remove the code from the cookbook.

```ruby
class Chef
  class DataCollector
    class Reporter < EventDispatch::Base
      private
      def send_to_data_collector(message)
        return unless data_collector_accessible?
        IO.write('/tmp/converge-status.json', JSON.generate(message))
        http.post(nil, message, headers)
      end
    end
  end
end
```

## Pre-creating nodes for sustained load

By default `chef-load start` creates each node's client and node object during that node's first
chef-client run. To test a Chef Infra Server that already holds a large fleet (for example 100,000
nodes) you usually want the nodes to exist _before_ the load starts, the way they do in production
where a provisioning system creates and bootstraps nodes over time. Otherwise the test is dominated
by a burst of client/node creation and never looks like a steady-state workload.

Do this in two steps:

1. `chef-load precreate` creates the clients and nodes at a controlled pace and writes a **nodes file**.
2. `chef-load start --nodes_file <file>` (or `--use_precreated_nodes`) simulates chef-client runs from those
   existing nodes. It never creates clients or nodes, and `node_replacement_rate` is ignored.

```sh
# 1. create 100,000 clients and nodes (the time depends on how fast your server accepts them, see "Pacing")
chef-load precreate --config chef-load.toml --num_nodes 100000

# 2. run the sustained load from those nodes, as often as you like
chef-load start --config chef-load.toml --use_precreated_nodes --interval 30
```

Each precreated node is a full object: ohai automatic attributes (from `ohai_json_file`), its policy name and
group (or run list and environment), and random tags. The policy or run list chosen at creation is stored in the nodes file
and reused on every later run, so a node keeps its identity. The same `load_mode`, `policy_name`/`policyfiles`,
`policy_group`, `run_list`/`run_lists`, `chef_environment` and `policyfile_percentage` settings apply as for `start`.

### Pacing

`precreate` will not overwhelm the server:

| Setting | Flag | Default | Meaning |
| --- | --- | --- | --- |
| `precreate_rate` | `--rate` | 100 | Maximum nodes created per second. `0` means unlimited. |
| `precreate_concurrency` | `--concurrency` | 50 | Maximum nodes being created at the same time. |
| `precreate_verify` | `--verify` | true | `GET` each client and node first and create only what is missing. |

The rate is a ceiling, not a guarantee: the Chef Server is usually the limit. On an 8-CPU Chef Automate server
(Chef Server 15.10) creating a node (a client plus a node) topped out at about 28 nodes/second, so 100,000 nodes would take about an hour
even with the default 100/s. The server's load average reached about 20 on 8 CPUs during that test, and
it recovered in a few minutes. Start with a few thousand nodes, watch the server, and size your run from the
rate shown in the progress log (`avg_per_sec`). A bigger `--rate` or `--concurrency` will not make the server faster.

When the server returns 429, 5xx or times out, the request is retried with exponential backoff and the
rate is halved (and recovers gradually as requests succeed). If 100 nodes in a row fail, `precreate` stops and reports the failure
instead of hammering a server that is down. 409 (already exists) counts as success. A heavily loaded Chef Server can also return transient 403 responses; those are retried up to 3 times, so a real permission problem (a bad key) still fails fast.

### Resuming

`precreate` is safe to interrupt (Ctrl-C) and to re-run with the same settings. It skips nodes already in the
nodes file, and with `--verify` it re-creates any client or node that was deleted from the server. To grow the fleet,
re-run with a larger `--num_nodes`. A nodes file is tied to its `node_name_prefix` and `chef_server_url`; `precreate`
refuses to continue a file created for another prefix or server.

### The nodes file

The nodes file defaults to `<node_name_prefix>-nodes.jsonl` in the **same directory as the config file**
(or in `$HOME` when no config file is used). Override it with `nodes_file` / `--nodes_file`. It is a JSON Lines file:
a header line followed by one line per node.

```json
{"type":"header","version":1,"node_name_prefix":"chef-load","num_nodes":100000,"load_mode":"policyfile","policy_group":"production","chef_server_url":"https://chef.example.com/organizations/demo/","created_at":"2026-12-01T20:24:21Z"}
{"type":"node","name":"chef-load-0","index":0,"mode":"policyfile","policy_name":"base","policy_group":"production"}
{"type":"node","name":"chef-load-1","index":1,"mode":"legacy","run_list":["role[web]"],"environment":"_default"}
```

When `start` uses a nodes file, `num_nodes` is taken from the file. The nodes are spread evenly across `interval` like
any other `start` run.

## Per-node client identity (`per_node_keys`)

By default every simulated node signs its requests with the one `client_name`/`client_key`, so the Chef Server sees a
single requestor. With `per_node_keys = true` each node authenticates as itself, like a real chef-client:

* chef-load generates an RSA-2048 key per node on the load host (`crypto/rand`, a bounded number of workers) and stores
  it as `<node_key_dir>/<node name>.pem`, mode 0600 (directory 0700). An existing key is reused, so reruns and
  `precreate` followed by `start` work. A key file with the wrong mode or content is an error and is never overwritten.
* The node's client is created with its `public_key` in the same `POST clients`, signed by `client_name`/`client_key`.
* All other requests of the node (node, cookbooks, roles, environments, policies, bookshelf, reports, data collector
  through the Chef API) are signed with the node's own name and key. The node object is created by the node's own client,
  which makes it the owner, as for a real chef-client. If `precreate` finds a node that already exists (for example
  created earlier by the admin), it adds the node's client to that node's read and update ACL, and replaces the client's
  default key if the server holds a different one.
* All identities share one HTTP transport (one connection pool and TLS session cache).

| Setting | Flag | Default | Meaning |
| --- | --- | --- | --- |
| `per_node_keys` | `--per_node_keys` | false | Opt in. When false nothing changes. |
| `node_key_dir` | `--node_key_dir` | `<node_name_prefix>-node-keys` next to the nodes file, else next to the config file (or in `$HOME`) | Where the keys live. Keep it between `precreate` and `start`. |

It needs `chef_server_url`, `client_name` and `client_key`. With `skip_client_creation` or a nodes file, the keys must
already exist (made by `precreate`). `per_node_keys` overrides `chef_server_creates_client_key` (a warning is logged).
The `Run ended` and startup log lines carry `identity` (the name requests are signed with) and `per_node_keys`.
The key directory holds private keys: protect it and delete it with the test.

### Example: `precreate`, then `start`, with per-node keys

Set `per_node_keys = true` in the config (or pass `--per_node_keys` to both commands) and keep `node_key_dir` the same
for both. The default directory is derived from the nodes file, so with the default settings the two commands agree.

```sh
# 1. create the clients (with their public keys) and the nodes; the keys are written to <prefix>-node-keys/
chef-load precreate --config chef-load.toml --num_nodes 1000 --per_node_keys

# 2. run from those nodes: every request is signed by the node itself, no key is generated
chef-load start --config chef-load.toml --use_precreated_nodes --interval 30 --per_node_keys

# 3. when the test is over, delete the clients and nodes on the server, then the private keys on this host
rm -r ./<node_name_prefix>-node-keys
```

What `precreate` does for each node:

| Situation | Action |
| --- | --- |
| Node and client do not exist | Make (or reuse) the key. `client_name` creates the client with the public key. The node's own client creates the node, so it owns it. |
| Client exists, holds another key | Replace its default key with this node's key, otherwise every request of the node is rejected with 401. |
| Node exists, made by another identity | Add the node's client to the node's read and update ACL, keeping the existing entries. |

`start` generates no keys when it runs from a nodes file: a node with no key file stops the run with an error, because the
server only has the public half. If you lose the key directory, run `precreate` again: it makes new keys and replaces the
default key of each existing client.

## Generation of nodes, actions and/or reports

Chef-load can also be used to generate a subset of data into a Chef Automate server.

### Generate Nodes (chef-client runs)

```bash
chef-load generate --nodes 60 --data_collector_url "https://automate.example.org/data-collector/v0/"
```

_Generated nodes are named `<node_name_prefix>-0` to `<node_name_prefix>-<N-1>`, the same as `start`._

### Generate Chef Actions

```bash
chef-load generate --actions 60 --data_collector_url "https://automate.example.org/data-collector/v0/"
```

### Generate both Chef Actions and Nodes (chef-client runs)

```bash
chef-load generate -n 60 -a 60 --data_collector_url "https://automate.example.org/data-collector/v0/"
```

### Generate data using a config file

```bash
chef-load generate --config chef-load.toml
```

## Build chef-load from source

### Natively with Go

To build chef-load you must have Go installed (the version in `go.mod`, currently 1.27.4).
Ref: <https://golang.org/dl/>

Dependencies are not vendored in git; Go downloads them on the first build (`go mod download`).

Get and install chef-load

```bash
go get github.com/chef/chef-load
```

It is easy to cross-compile chef-load for other platforms.
Options for `$GOOS` and `$GOARCH` are listed in the following link.
Ref: <https://golang.org/doc/install/source#environment>

The following command will create a chef-load executable file for linux amd64 in `$PWD/bin`:

```bash
make bin
```

You can also set the OS and arch:

```bash
make bin GOOS=$GOOS GOARCH=$GOARCH
```

To build every release platform (linux, windows: amd64 and arm64; macOS: arm64) into `dist/`:

```bash
make dist VERSION=4.1.0
```

### Natively with Habitat

To build chef-load using habitat you have to first, install Habitat: <https://www.habitat.sh/docs/install-habitat/>

The plan has no Go (or glibc) dependency. It downloads the official Go toolchain that `go.mod` asks for, checks it
against the SHA-256 published next to the archive, and builds with it (`habitat/lib/go-toolchain.sh`). It also
downloads the Go modules, so the studio needs network access. A Go bump in `go.mod` needs no change to the plan.
`habitat/plan.sh` builds x86_64-linux, aarch64-linux and aarch64-darwin (Habitat builds each target natively);
`habitat/plan.ps1` builds Windows. The targets built on release are listed in `.bldr.toml`.

Get and install chef-load:

```bash
git clone https://github.com/chef/chef-load
```

Enter the Habitat studio and build chef-load:

```bash
cd chef-load
hab studio enter
[1][default:/src:0]# build

   -- truncated-output --

   chef-load:
   chef-load: I love it when a plan.sh comes together.
   chef-load:
   chef-load: Build time: 0m35s
[2][default:/src:0]#
```

## License

chef-load - a tool that simulates Chef Client API load on a Chef Server and/or a Chef Automate server

|                      |                                                    |
|:---------------------|:---------------------------------------------------|
| **Author:**          | Jeremiah Snapp (<jeremiah@chef.io>)                |
| **Copyright:**       | Copyright 2026 Progress Software Corporation, Inc. |
| **License:**         | Apache License, Version 2.0                        |

```text
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
```
