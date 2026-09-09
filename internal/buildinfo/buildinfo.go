// Package buildinfo reports the identity of the running binary.
//
// Every audit row, close decision and scorecard records the build that produced
// it. A result that cannot be attributed to a specific build is not
// reproducible, and reproducibility is the Phase 1 gate.
package buildinfo

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
)

// Version is set at link time:
//
//	go build -ldflags "-X colending/internal/buildinfo.Version=v0.1.0"
//
// It stays "dev" for `go run`, which is the documented development path.
var Version = "dev"

// Info identifies a build. It is embedded verbatim in run records.
type Info struct {
	Version   string `json:"version"`
	Revision  string `json:"revision"`
	Modified  bool   `json:"modified"`
	BuildTime string `json:"build_time"`
	GoVersion string `json:"go_version"`
	Platform  string `json:"platform"`
}

// Get reads the build identity. The VCS fields are stamped by the Go toolchain
// when building inside a Git worktree; they are empty otherwise (notably under
// `go run` on some toolchains), which is reported honestly rather than faked.
func Get() Info {
	info := Info{
		Version:   Version,
		GoVersion: runtime.Version(),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
	}

	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return info
	}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			info.Revision = s.Value
		case "vcs.time":
			info.BuildTime = s.Value
		case "vcs.modified":
			info.Modified = s.Value == "true"
		}
	}
	return info
}

// ShortRevision returns the abbreviated commit, suffixed with "-dirty" when the
// worktree had uncommitted changes at build time. A dirty build is a build
// whose source cannot be recovered from the commit alone, so it is always
// marked.
func (i Info) ShortRevision() string {
	if i.Revision == "" {
		return "unknown"
	}
	rev := i.Revision
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if i.Modified {
		rev += "-dirty"
	}
	return rev
}

func (i Info) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "colending-control-tower %s\n", i.Version)
	fmt.Fprintf(&b, "  revision   %s\n", i.ShortRevision())
	if i.BuildTime != "" {
		fmt.Fprintf(&b, "  built      %s\n", i.BuildTime)
	}
	fmt.Fprintf(&b, "  go         %s\n", i.GoVersion)
	fmt.Fprintf(&b, "  platform   %s\n", i.Platform)
	return b.String()
}
