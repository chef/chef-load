package chef_load

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersion(t *testing.T) {
	set := func(kv ...string) []debug.BuildSetting {
		var s []debug.BuildSetting
		for i := 0; i < len(kv); i += 2 {
			s = append(s, debug.BuildSetting{Key: kv[i], Value: kv[i+1]})
		}
		return s
	}
	main := debug.Module{Path: modulePath, Version: "(devel)"}
	dep := func(r *debug.Module) []*debug.Module {
		return []*debug.Module{{Path: "other/x", Version: "v9.9.9"}, {Path: modulePath, Version: "v4.1.1-0.20261222-39bc2f41d5b0", Replace: r}}
	}
	rev := "39bc2f41d5b0aabbccdd00112233445566778899"
	tests := []struct {
		name string
		bi   *debug.BuildInfo
		want string
	}{
		{"nil build info", nil, "4.1.0"},
		{"main without vcs", &debug.BuildInfo{Main: main}, "4.1.0"},
		{"main with vcs", &debug.BuildInfo{Main: main, Settings: set("vcs.revision", rev, "vcs.modified", "false")}, "4.1.0+39bc2f41d5b0"},
		{"main dirty", &debug.BuildInfo{Main: main, Settings: set("vcs.revision", rev, "vcs.modified", "true")}, "4.1.0+39bc2f41d5b0-dirty"},
		{"ldflags override", &debug.BuildInfo{Main: main, Settings: set("-ldflags", "-X github.com/chef/chef-load/v4/lib.VERSION=5.0.0", "vcs.revision", rev)}, "4.1.0"},
		{"dependency", &debug.BuildInfo{Main: debug.Module{Path: "github.com/chef/chef-support"}, Deps: dep(nil)}, "4.1.1-0.20261222-39bc2f41d5b0"},
		{"dependency replaced by module", &debug.BuildInfo{Main: debug.Module{Path: "x"}, Deps: dep(&debug.Module{Path: "github.com/fork/chef-load", Version: "v4.2.0"})}, "4.2.0"},
		{"dependency replaced locally", &debug.BuildInfo{Main: debug.Module{Path: "x"}, Deps: dep(&debug.Module{Path: "../chef-load"})}, "4.1.0+replaced"},
		{"unrelated deps", &debug.BuildInfo{Main: debug.Module{Path: "x"}}, "4.1.0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveVersion("4.1.0", tc.bi); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}
