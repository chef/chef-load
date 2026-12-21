# shellcheck shell=bash disable=SC2034,SC2154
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
    core/bash
    core/cacerts
    core/coreutils
    core/curl
    core/gzip
    core/make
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
  build_line "copying binary: $PLAN_CONTEXT"
  (
    cd "$PLAN_CONTEXT/../" || exit 1
    make bin BIN="${pkg_prefix}/bin/" GOOS="$gp_go_os" GOARCH="$gp_go_arch" VERSION="${pkg_version}"
  )
}

do_strip() {
    :
}
