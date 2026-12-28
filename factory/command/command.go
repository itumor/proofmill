// Package command lets other packages add a subcommand to proofmill without a change to package cli.
package command

import (
	"context"

	"github.com/sortie-ai/sortie/factory/config"
)

// Env is what a subcommand gets.
type Env struct {
	Config *config.Config
	Data   string // folder with the audit log and one folder per route
	Actor  string
	Role   string
}

type Command struct {
	Help string
	Run  func(ctx context.Context, e Env, args []string) error
}

// All holds every added subcommand by name. Fill it in an init function.
var All = map[string]Command{}
