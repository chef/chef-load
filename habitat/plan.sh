pkg_name=chef-load
pkg_origin=chef
pkg_version="4.0.0"
pkg_license=('Apache-2.0')
pkg_description="A tool that simulates Chef Client API load on a Chef Server and/or a Chef Automate server"
pkg_upstream_url="https://github.com/chef/chef-load"
pkg_bin_dirs=(bin)
pkg_deps=(core/glibc)
pkg_build_deps=(
    core/bash
    core/make
    # FIXME: go.mod requires Go 1.27.4, but Habitat has no core/go1_27 package yet
    # (the newest is core/go1_26, max 1.26.9), so this plan cannot build until one is
    # published. Then pin core/go1_27 here. Pinning an older Go will fail with
    # "go.mod requires go >= 1.27.4".
    core/go1_24/1.24.4/20250619055529
)
pkg_binds_optional=(
  [automate]="port"
  [chef-server]="port"
)

do_build() {
    return 0
}

do_install() {
  build_line "copying binary: $PLAN_CONTEXT"
  (
    cd "$PLAN_CONTEXT/../"
    make bin BIN="${pkg_prefix}/bin/" CGO_ENABLED=0 BUILD_COMMIT="" VERSION="${pkg_version}"
  )
}

do_strip() {
    :
}
