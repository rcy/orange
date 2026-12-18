package main

import (
	"runtime/debug"
	"testing"
)

func TestVersionString(t *testing.T) {
	const fullRev = "abcdef1234567890abcdef1234567890abcdef12"
	vcs := func(modified string) []debug.BuildSetting {
		return []debug.BuildSetting{
			{Key: "vcs", Value: "git"},
			{Key: "vcs.revision", Value: fullRev},
			{Key: "vcs.time", Value: "2026-12-16T10:00:00Z"},
			{Key: "vcs.modified", Value: modified},
		}
	}
	tests := []struct {
		name     string
		override string
		info     *debug.BuildInfo
		ok       bool
		want     string
	}{
		{name: "no build info", ok: false, want: "orange (unknown)"},
		{
			name: "devel with vcs",
			info: &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: vcs("false")},
			ok:   true,
			want: "orange (devel) (abcdef123456, 2026-12-16T10:00:00Z)",
		},
		{
			name: "dirty",
			info: &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: vcs("true")},
			ok:   true,
			want: "orange (devel) (abcdef123456-dirty, 2026-12-16T10:00:00Z)",
		},
		{
			name: "no vcs settings",
			info: &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}},
			ok:   true,
			want: "orange (devel)",
		},
		{
			name: "empty main version",
			info: &debug.BuildInfo{},
			ok:   true,
			want: "orange (devel)",
		},
		{
			name:     "ldflags override wins",
			override: "v1.2.3",
			info:     &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: vcs("false")},
			ok:       true,
			want:     "orange v1.2.3 (abcdef123456, 2026-12-16T10:00:00Z)",
		},
		{
			name: "module version passed through",
			info: &debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-20261216100000-abcdef123456"}, Settings: vcs("false")},
			ok:   true,
			want: "orange v0.0.0-20261216100000-abcdef123456 (abcdef123456, 2026-12-16T10:00:00Z)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := versionString(tt.override, tt.info, tt.ok); got != tt.want {
				t.Errorf("versionString() = %q, want %q", got, tt.want)
			}
		})
	}
}
