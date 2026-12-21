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

// The version is composed by three elements:
//
// 1) Version (semver)
// 2) TODO: SHA (The git sha from HEAD)
// 3) TODO: Built time (Time we built our binary)
//
// Release builds pass the version through the linker (see the Makefile and
// .github/workflows/release.yml):
// => go build -ldflags "-X github.com/chef/chef-load/v4/lib.VERSION=x.x.x" ...
//
// release-please updates VERSION (and pkg_version in habitat/plan.sh) when it
// prepares a release, using the x-release-please-version marker.
var (
	VERSION string = "4.0.0" // x-release-please-version
	//BUILD_TIME string = "DATE"
	//SHA        string = "4f1un3"
)
