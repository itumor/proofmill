package main

import (
	"fmt"
	"runtime"
)

// Version, Commit, and Date are set at build time via -ldflags.
var (
	Version = "dev"
	Commit  = "unknown"
	Date    = "unknown"
)

func versionBanner() string { return banner("sortie") }

func banner(program string) string {
	return fmt.Sprintf("%s %s (commit: %s, built: %s, %s, %s/%s)\n",
		program, Version, shortCommit(Commit), Date, runtime.Version(), runtime.GOOS, runtime.GOARCH)
}

func shortCommit(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
