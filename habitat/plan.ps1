# Chef Habitat plan for chef-load (x86_64-windows and aarch64-windows).
#
# The Linux and macOS targets are built by habitat/plan.sh. The targets are listed
# in ../.bldr.toml.
#
# Go is not a Habitat dependency: the build downloads the official Go toolchain
# that go.mod asks for and checks it against the SHA-256 published next to the
# archive, so a Go bump in go.mod needs no change here.
$ErrorActionPreference = "Stop"
$PSDefaultParameterValues['*:ErrorAction'] = 'Stop'

# The Chef Habitat stable channel is deprecated: resolve build dependencies from base-2025.
$env:HAB_BLDR_CHANNEL = "base-2025"
$env:HAB_REFRESH_CHANNEL = "base-2025"

$pkg_name = "chef-load"
$pkg_origin = "chef"
$pkg_license = @("Apache-2.0")
$pkg_description = "A tool that simulates Chef Client API load on a Chef Server and/or a Chef Automate server"
$pkg_upstream_url = "https://github.com/chef/chef-load"
$pkg_bin_dirs = @("bin")

# chef-load is a static Go binary (CGO_ENABLED=0): no runtime dependencies.
$pkg_deps = @()
$pkg_build_deps = @()

$project_root = (Resolve-Path "$PLAN_CONTEXT/..").Path

# pkg_version is the version release-please keeps in .release-please-manifest.json.
function pkg_version {
    $manifest = Get-Content -Raw "$project_root/.release-please-manifest.json" | ConvertFrom-Json
    $manifest.'.'
}

function Invoke-Before {
    Set-PkgVersion
}

# There is no source archive: the build copies what it needs from the checkout.
function Invoke-Download { }
function Invoke-Verify { }

function Invoke-Unpack {
    $src = "$HAB_CACHE_SRC_PATH/$pkg_dirname"
    if (Test-Path $src) { Remove-Item -Recurse -Force $src }
    New-Item -ItemType Directory -Force -Path $src | Out-Null
    foreach ($item in @("go.mod", "go.sum", "main.go", "commands", "lib", "sample-data", "LICENSE")) {
        Copy-Item -Recurse -Force "$project_root/$item" "$src/"
    }
}

# The Go version go.mod asks for: its toolchain line, else its go line.
function Get-GoVersion($GoMod) {
    $go = ""
    $toolchain = ""
    foreach ($line in Get-Content $GoMod) {
        if ($line -match '^toolchain\s+go(\d\S*)') { $toolchain = $Matches[1] }
        elseif ($line -match '^go\s+(\d\S*)') { $go = $Matches[1] }
    }
    if ($toolchain) { $toolchain } else { $go }
}

function Install-Go($Version) {
    $arch = if ($pkg_target -like "aarch64*" -or $env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" }
    $file = "go$Version.windows-$arch.zip"
    $base = "https://dl.google.com/go"
    $dest = "$HAB_CACHE_SRC_PATH/go-toolchain"
    if (Test-Path $dest) { Remove-Item -Recurse -Force $dest }
    New-Item -ItemType Directory -Force -Path $dest | Out-Null
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

    Write-BuildLine "Downloading Go $Version for windows/$arch"
    Invoke-WebRequest -UseBasicParsing -Uri "$base/$file" -OutFile "$dest/$file"
    $want = ([string](Invoke-WebRequest -UseBasicParsing -Uri "$base/$file.sha256").Content).Trim()
    $got = (Get-FileHash -Algorithm SHA256 "$dest/$file").Hash
    if (-not $want -or $got -ne $want) {
        throw "SHA-256 of $file is $got, expected '$want'"
    }
    Expand-Archive -Path "$dest/$file" -DestinationPath $dest
    Remove-Item "$dest/$file"

    $env:GOROOT = "$dest/go"
    $env:PATH = "$env:GOROOT/bin;$env:PATH"
    # The toolchain downloaded above is the one that builds; never fetch another.
    $env:GOTOOLCHAIN = "local"
    Write-BuildLine "Using $(& go version)"
    return $arch
}

function Invoke-Build {
    $src = "$HAB_CACHE_SRC_PATH/$pkg_dirname"
    Push-Location $src
    try {
        $env:CGO_ENABLED = "0"
        $env:GOCACHE = "$HAB_CACHE_SRC_PATH/go-cache"
        $env:GOPATH = "$HAB_CACHE_SRC_PATH/go-path"
        $arch = Install-Go (Get-GoVersion "go.mod")

        # The -X path must include /v4 or the flag silently does nothing.
        $ldflags = "-X github.com/chef/chef-load/v4/lib.VERSION=$pkg_version"
        Write-BuildLine "Building chef-load for windows/$arch"
        $env:GOOS = "windows"
        $env:GOARCH = $arch
        & go build -buildvcs=false -ldflags $ldflags -o chef-load.exe ./
        if ($LASTEXITCODE -ne 0) { throw "go build (windows/$arch) failed" }
    } finally {
        Remove-Item Env:GOOS -ErrorAction SilentlyContinue
        Remove-Item Env:GOARCH -ErrorAction SilentlyContinue
        Pop-Location
    }
}

function Invoke-Install {
    $src = "$HAB_CACHE_SRC_PATH/$pkg_dirname"
    New-Item -ItemType Directory -Force -Path "$pkg_prefix/bin" | Out-Null
    Copy-Item -Force "$src/chef-load.exe" "$pkg_prefix/bin/chef-load.exe"
    Copy-Item -Force "$src/LICENSE" "$pkg_prefix/LICENSE"

    # The package is built natively, so the binary can be run to prove it is the
    # one for this release.
    $reported = (& "$pkg_prefix/bin/chef-load.exe" version) -join " "
    Write-BuildLine "chef-load version: $reported"
    if ($reported -notlike "*$pkg_version*") {
        throw "chef-load reports '$reported', expected version $pkg_version"
    }
}
