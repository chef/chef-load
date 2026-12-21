# shellcheck shell=bash disable=SC2154
#
# Go for the Chef Habitat plan. Go is not a Habitat dependency: core/go is
# missing or too old for most targets. The build downloads the official Go
# toolchain that go.mod asks for and checks it against the SHA-256 published
# next to the archive, so a Go bump in go.mod needs no change here.
#
# Sourced from habitat/plan.sh.

gp_go_arch=""
gp_go_os=""

# The Go version go.mod asks for: its toolchain line, else its go line.
gp_go_version() {
  local gomod="$1" line go="" toolchain=""
  while IFS= read -r line; do
    if [[ $line =~ ^toolchain[[:space:]]+go([0-9][^[:space:]]*) ]]; then
      toolchain="${BASH_REMATCH[1]}"
    elif [[ $line =~ ^go[[:space:]]+([0-9][^[:space:]]*) ]]; then
      go="${BASH_REMATCH[1]}"
    fi
  done <"$gomod"
  echo "${toolchain:-$go}"
}

# Download, verify and unpack the Go toolchain for this machine, then put it on
# PATH. Habitat builds each target natively, so the Go host is the pkg_target.
gp_install_go() {
  local version="$1" file base dest want got
  case "$pkg_target" in
    x86_64-linux) gp_go_os=linux gp_go_arch=amd64 ;;
    aarch64-linux) gp_go_os=linux gp_go_arch=arm64 ;;
    aarch64-darwin) gp_go_os=darwin gp_go_arch=arm64 ;;
    *) exit_with "no Go toolchain mapping for pkg_target $pkg_target" 1 ;;
  esac
  [[ -n $version ]] || exit_with "no go version found in go.mod" 1

  file="go${version}.${gp_go_os}-${gp_go_arch}.tar.gz"
  base="https://dl.google.com/go"
  dest="$HAB_CACHE_SRC_PATH/go-toolchain"
  SSL_CERT_FILE="$(pkg_path_for core/cacerts)/ssl/cert.pem"
  export SSL_CERT_FILE

  build_line "Downloading Go $version for $gp_go_os/$gp_go_arch"
  rm -rf "$dest"
  mkdir -p "$dest"
  curl --fail --silent --show-error --location --retry 3 --output "$dest/$file" "$base/$file" ||
    exit_with "cannot download $base/$file" 1
  want="$(curl --fail --silent --show-error --location --retry 3 "$base/$file.sha256")" ||
    exit_with "cannot download $base/$file.sha256" 1
  want="${want//[[:space:]]/}"
  got="$(sha256sum "$dest/$file")"
  got="${got%% *}"
  [[ -n $want && $got == "$want" ]] ||
    exit_with "SHA-256 of $file is $got, expected '$want'" 1

  tar -xzf "$dest/$file" -C "$dest"
  rm -f "$dest/$file"
  export GOROOT="$dest/go"
  export PATH="$GOROOT/bin:$PATH"
  # The toolchain downloaded above is the one that builds; never fetch another.
  export GOTOOLCHAIN=local
  build_line "Using $(go version)"
}
