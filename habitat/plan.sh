# shellcheck shell=bash disable=SC2034,SC2154
# Chef Habitat plan for chef-load: x86_64-linux, aarch64-linux and aarch64-darwin
# (the same plan; Habitat builds each target natively). habitat/plan.ps1 builds the
# Windows packages. The targets are listed in ../.bldr.toml. See README.md.
# The Chef Habitat stable channel is deprecated: resolve build dependencies from base-2025.
export HAB_BLDR_CHANNEL="base-2025"
export HAB_REFRESH_CHANNEL="base-2025"

pkg_name=chef-load
pkg_origin=chef
pkg_version="4.1.0" # x-release-please-version
pkg_license=('Apache-2.0')
pkg_description="A tool that simulates Chef Client API load on a Chef Server and/or a Chef Automate server"
pkg_upstream_url="https://github.com/chef/chef-load"
pkg_bin_dirs=(bin)
# chef-load is a static Go binary (CGO_ENABLED=0): no runtime dependencies.
pkg_deps=()
# Go is not a build dependency either: the build downloads the official toolchain
# that go.mod asks for (see habitat/lib/go-toolchain.sh).
pkg_build_deps=(
    core/cacerts
    core/coreutils
    core/curl
    core/gzip
    core/tar
)

gp_repo_root="$(cd "$PLAN_CONTEXT/.." && pwd)"
# shellcheck source=habitat/lib/go-toolchain.sh
source "$gp_repo_root/habitat/lib/go-toolchain.sh"

pkg_binds_optional=(
  [automate]="port"
  [chef-server]="port"
)

do_setup_environment() {
  # vendor/ is not tracked, so `go build` downloads the modules (proxy.golang.org),
  # which needs a writable cache and network access in the studio.
  export GOPATH="${HAB_CACHE_SRC_PATH}/go"
  export GOCACHE="${HAB_CACHE_SRC_PATH}/go-build"
  export GOFLAGS="-buildvcs=false"
}

do_prepare() {
  gp_install_go "$(gp_go_version "$gp_repo_root/go.mod")"
}

do_build() {
    return 0
}

do_install() {
  local reported
  build_line "building chef-load for $gp_go_os/$gp_go_arch"
  mkdir -p "${pkg_prefix}/bin"
  (
    cd "$gp_repo_root" || exit 1
    CGO_ENABLED=0 GOOS="$gp_go_os" GOARCH="$gp_go_arch" \
      go build -ldflags "-X github.com/chef/chef-load/v4/lib.VERSION=${pkg_version}" \
      -o "${pkg_prefix}/bin/chef-load" ./
  ) || exit_with "go build failed" 1

  # The package is built natively, so the binary can be run to prove it is the
  # one for this release (the -X path must include /v4 or it silently does nothing).
  reported="$("${pkg_prefix}/bin/chef-load" version)"
  build_line "chef-load version: $reported"
  [[ $reported == *"${pkg_version}"* ]] ||
    exit_with "chef-load reports '$reported', expected version ${pkg_version}" 1
}

do_strip() {
    :
}
