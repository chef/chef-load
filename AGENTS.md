# AGENTS.md

chef-load simulates Chef Infra Client API traffic against a Chef Infra Server and/or a Chef Automate
(data collector) server. Go module `github.com/chef/chef-load/v4`; the Go version is whatever `go.mod` says.

## Layout

| Path | Purpose |
| --- | --- |
| `main.go` | Calls `commands.Execute()` |
| `commands/` | cobra commands (`start`, `generate`, `precreate`, `init`, `version`). `root.go` holds global flags and `configFromViper()` |
| `lib/config.go` | `Config` struct, `Default()`, and the sample config printed by `chef-load init` |
| `lib/service.go` | `Start()`: the continuous load loop, signal handling, API request profile |
| `lib/chef_client_run.go` | `ChefClientRun()`: one simulated chef-client run (policyfile or legacy) |
| `lib/precreate.go`, `lib/node_spec.go`, `lib/throttle.go` | `chef-load precreate`, the nodes file (JSONL), and the adaptive rate limiter |
| `lib/generator.go`, `lib/chef_actions.go`, `lib/compliance_generator.go`, `lib/liveness_agent.go` | The `generate` command's data |
| `lib/util.go` | `apiRequest()`, the shared API client, JSON file cache, request-profile aggregation |
| `lib/data_collector.go` | Automate data-collector client and message bodies |
| `habitat/`, `.bldr.toml`, `.expeditor/` | Habitat plans (`plan.sh`: linux/macOS, `plan.ps1`: Windows), build targets and Expeditor pipeline |
| `sample-data/` | Sample ohai, converge and compliance JSON |

## Commands

```sh
go build ./...                    # build
go vet ./... && gofmt -l .        # must print nothing from gofmt
go test -race -count=1 ./...      # unit tests (no network, no real Chef Server needed). commands/ re-runs the test binary as chef-load (see TestMain)
go mod tidy                       # after any dependency change
govulncheck ./...                 # before a release
make bin                          # linux/amd64 binary into bin/ (GOOS/GOARCH overridable)
```

`vendor/` is **not** tracked in git (it is in `.gitignore`). Do not re-add it or reintroduce `-mod=vendor`.
`habitat/plan.sh` has no Go or glibc dependency: `habitat/lib/go-toolchain.sh` downloads the official Go toolchain that `go.mod` asks for (its `toolchain` line, else its `go` line), verifies the SHA-256 published at `dl.google.com/go/<file>.sha256`, and builds with it; modules are downloaded too (network needed in the studio). A Go bump in `go.mod` needs no plan change. `GOTOOLCHAIN=local` stops Go from fetching another toolchain.

## Conventions

- Node names are always `NodeName(prefix, i)` = `<prefix>-<i>` with a **zero-based** index. Never build names by hand;
  the request-profile regex in `lib/util.go` relies on the `-<digits>` suffix.
- Every API call goes through `apiRequest()`. It logs to the request log, feeds the `requests` channel for the profile,
  and drains the body. Never call the go-chef client directly from run code.
- `getAPIClient()` returns a cached client. All simulated runs share its HTTP transport; do not create a client per run.
- `SkipSSL: true` is **intentional** (servers with custom or self-signed certificates). Do not "fix" it.
- Sample JSON is read through `parseJSONFile()`, which caches the raw bytes and decodes a fresh map per call. Callers mutate
  the result, so never cache the decoded map.
- Config keys: `mapstructure` tag on `Config`, a default in `Default()`, documentation in the sample config in
  `lib/config.go`, and (when a flag exists) a flag bound through viper. All four must agree.
- The sample config is a Go raw string: it cannot contain backticks.
- Tests use `testify`. Anything that talks to a server uses `httptest` (see `fakeChefServer` in `lib/precreate_test.go`).
  Never need a real Chef Server for `go test`.
- Source files carry the Apache 2.0 header used in the existing files.
- Docs ship with the code: update `README.md`, and the sample config in the same change. Do not edit `CHANGELOG.md`: release-please generates it from the conventional-commit subjects (`feat:`, `fix:`, ...), so put the user-visible summary in the commit/PR title.
- Commits need a DCO sign-off (`git commit -s`). PRs that were written with AI assistance say so, naming the agent, version and model.

## Behavior to know before changing things

- **`start` with a nodes file** (`--nodes_file` / `--use_precreated_nodes`) sets `NumNodes` from the file, forces
  `SkipClientCreation`, and ignores `node_replacement_rate`. Each node's policy or run_list/environment comes from the file
  (`runner.Spec`), not from random selection.
- **`precreate`** is idempotent. It is paced by `throttle` (a ceiling that halves on 429/5xx/timeouts and recovers), retries with
  backoff, treats 409 as success, retries 403 up to 3 times (an overloaded Chef Server returns transient 403s), and aborts after 100 consecutive node failures. The nodes file is appended and flushed
  incrementally; a partial trailing line is dropped and truncated on resume. A nodes file is bound to its prefix and server URL.
- The default nodes-file location is next to the config file (`ResolveNodesFile`), or `$HOME` when there is no config file.
- **`per_node_keys`** (default off, off = old behaviour): each node signs as itself with its own RSA key from `node_key_dir`
  (`lib/node_keys.go`). The admin creates the client with `public_key`; the node's own client creates the node (ownership).
  All per-node clients share one `http.Transport` (`getSharedAPIClient`, `lib/util.go`). Keys are never logged.
- In `mixed` mode the first `policyfile_percentage` of node *indexes* use policyfiles.
- `Start()` runs forever and exits through the signal goroutine's `os.Exit`; it only returns an error during setup.

## Known issues (not yet fixed)

- `generate` and `start` create nodes differently; `generate` produces random data (`lib/generator.go`) while `start` simulates
  runs. Historical `generate` data is not interchangeable with precreated nodes.
- Many `// TODO: Check errors` spots remain around data-collector client creation in `lib/chef_client_run.go` and `lib/service.go`.
- Command code still uses `log.Fatal` / `os.Exit` directly (the CLI tests run the real binary to cover those paths), and an unknown sub-command is silently ignored with exit 0.
- The liveness agent starts one goroutine per ping with no bound.
- `lib/version.go` and `habitat/plan.sh` are updated by release-please (the `x-release-please-version` marker on the version line). Release binaries are stamped through `-ldflags -X github.com/chef/chef-load/v4/lib.VERSION`; the path must include `/v4` or the flag silently does nothing, and the release workflow fails if the binary reports the wrong version.
- The default `DataCollectorToken` in `lib/config.go` is the well-known Automate test token, not a secret.

## Releases

- `CHANGELOG.md` is written by release-please (no `Unreleased` section; do not edit it by hand).
- release-please's workflow calls `release.yml` (tags made with `GITHUB_TOKEN` do not trigger other workflows) to upload the
  GitHub release assets; `release.yml` also runs by hand with a `tag` input to backfill. Platforms are `PLATFORMS` in the `Makefile`.
- Expeditor's `habitat/build` builds the targets in `.bldr.toml` (without that file only x86_64-linux is built) and promotes
  `unstable` -> `base-2025`. aarch64-windows is not built by Expeditor:
  `habitat-aarch64-windows.yml` builds it on `windows-11-arm` on every push to `main` and uploads it to `unstable` and `base-2025`
  (org secret `HAB_AUTH_TOKEN`, which also supplies the `chef` signing key). The `habitat.yml` workflow builds every target on pull requests.

## Do not

- Commit `bin/chef-load`, `vendor/`, `*.log`, `*-nodes.jsonl`, or private keys (all but the keys are ignored).
- Add dependencies without checking the standard library first.
- Change the nodes-file format without bumping `ManifestVersion` and keeping `ReadManifest` backward compatible.
