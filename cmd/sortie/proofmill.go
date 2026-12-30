package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/cli" // also registers agent kind "proofmill"
)

// isProofmill also takes the name of a release file, such as proofmill_0.1.0_linux_amd64.
func isProofmill(program string) bool {
	name := strings.TrimSuffix(filepath.Base(program), ".exe")
	return name == proofmill.Name || strings.HasPrefix(name, proofmill.Name+"_")
}

// entry starts proofmill when the binary has that name, and the plain orchestrator otherwise.
func entry(ctx context.Context, argv []string) int {
	if isProofmill(argv[0]) {
		if len(argv) == 2 && (argv[1] == "version" || argv[1] == "--version" || argv[1] == "-version") {
			fmt.Print(banner(proofmill.Name))
			return 0
		}
		return cli.Main(ctx, argv[1:], run)
	}
	return run(ctx, argv[1:], os.Stdout, os.Stderr)
}
