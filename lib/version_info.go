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

import (
	"runtime/debug"
	"strings"
	"sync"
)

const modulePath = "github.com/chef/chef-load/v4"

// ResolveVersion computes the effective version from the VERSION constant and
// the build info (which may be nil):
//
//  1. an ldflags "-X ...lib.VERSION=" override wins as is;
//  2. chef-load as main module: VERSION+<short sha>[-dirty] from VCS settings;
//  3. chef-load as a dependency: the module's pseudo-version (a local
//     replace directive reports VERSION+replaced);
//  4. otherwise VERSION unchanged.
func ResolveVersion(constant string, bi *debug.BuildInfo) string {
	if bi == nil {
		return constant
	}
	settings := map[string]string{}
	for _, s := range bi.Settings {
		settings[s.Key] = s.Value
	}
	if strings.Contains(settings["-ldflags"], "lib.VERSION=") {
		return constant
	}
	if bi.Main.Path == modulePath {
		rev := settings["vcs.revision"]
		if rev == "" {
			return constant
		}
		if len(rev) > 12 {
			rev = rev[:12]
		}
		v := constant + "+" + rev
		if settings["vcs.modified"] == "true" {
			v += "-dirty"
		}
		return v
	}
	for _, d := range bi.Deps {
		if d.Path != modulePath {
			continue
		}
		if d.Replace != nil {
			d = d.Replace
		}
		if d.Version == "" || d.Version == "(devel)" {
			return constant + "+replaced"
		}
		return strings.TrimPrefix(d.Version, "v")
	}
	return constant
}

var (
	versionOnce     sync.Once
	effectiveVerStr string
)

// EffectiveVersion is the version to log or display; computed once.
func EffectiveVersion() string {
	versionOnce.Do(func() {
		bi, ok := debug.ReadBuildInfo()
		if !ok {
			bi = nil
		}
		effectiveVerStr = ResolveVersion(VERSION, bi)
	})
	return effectiveVerStr
}
