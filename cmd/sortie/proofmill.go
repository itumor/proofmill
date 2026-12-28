package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	proofmill "github.com/sortie-ai/sortie"
	"github.com/sortie-ai/sortie/internal/factory/cli" // also registers agent kind "proofmill"
)

// entry starts proofmill when the binary has that name, and the plain orchestrator otherwise.
func entry(ctx context.Context, argv []string) int {
	if strings.TrimSuffix(filepath.Base(argv[0]), ".exe") == proofmill.Name {
		return cli.Main(ctx, argv[1:], run)
	}
	return run(ctx, argv[1:], os.Stdout, os.Stderr)
}
