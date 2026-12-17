pkg_name=chef-load
pkg_origin=chef
pkg_version="4.0.0" # x-release-please-version
pkg_license=('Apache-2.0')
pkg_description="A tool that simulates Chef Client API load on a Chef Server and/or a Chef Automate server"
pkg_upstream_url="https://github.com/chef/chef-load"
pkg_bin_dirs=(bin)
pkg_deps=(core/glibc)
pkg_build_deps=(
    core/bash
    core/make
    # go.mod sets the minimum Go version (1.27.4). core/go27 is the newest line, so
    # new patch releases are picked up automatically. When go.mod moves to a newer
    # Go line (for example 1.28), change this to core/go28.
    core/go27
)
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
  # core/go27 ships no $GOROOT/go.env, so Go's default GOPROXY and GOSUMDB are empty
  # and module downloads fail ("GOPROXY list is not the empty string, but contains no
  # entries"). Set them here; export GOPROXY/GOSUMDB first to use your own proxy.
  export GOPROXY="${GOPROXY:-https://proxy.golang.org,direct}"
  export GOSUMDB="${GOSUMDB:-sum.golang.org}"
  # Never download a different Go toolchain: if core/go27 is older than go.mod
  # requires, fail here instead of silently building with another toolchain.
  export GOTOOLCHAIN=local
}

do_build() {
    return 0
}

do_install() {
  build_line "copying binary: $PLAN_CONTEXT"
  (
    cd "$PLAN_CONTEXT/../"
    make bin BIN="${pkg_prefix}/bin/" VERSION="${pkg_version}"
  )
}

do_strip() {
    :
}
