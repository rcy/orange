package main

import (
	"flag"
	"fmt"
	"runtime/debug"
)

// version, when set with -ldflags "-X main.version=...", overrides the
// version read from the binary's build info.
var version string

// runVersion prints which build of orange is running.
func runVersion(args []string) {
	fs := flag.NewFlagSet("orange version", flag.ExitOnError)
	fs.Parse(args)
	info, ok := debug.ReadBuildInfo()
	fmt.Println(versionString(version, info, ok))
}

// versionString formats the version line from an ldflags override and the
// build info the Go toolchain embeds: "orange <ver> (<rev>[-dirty], <time>)".
// The revision part is left out when the build has no VCS stamp (go run, or
// -buildvcs=false).
func versionString(override string, info *debug.BuildInfo, ok bool) string {
	if !ok || info == nil {
		if override != "" {
			return "orange " + override
		}
		return "orange (unknown)"
	}
	ver := override
	if ver == "" {
		ver = info.Main.Version
	}
	if ver == "" {
		ver = "(devel)"
	}
	var rev, vcsTime string
	var dirty bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		case "vcs.time":
			vcsTime = s.Value
		}
	}
	out := "orange " + ver
	if rev == "" {
		return out
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if dirty {
		rev += "-dirty"
	}
	if vcsTime == "" {
		return out + " (" + rev + ")"
	}
	return out + " (" + rev + ", " + vcsTime + ")"
}
