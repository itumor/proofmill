// Package command lets other packages add a subcommand to proofmill without a change to package cli.
package command

import (
	"context"
	"fmt"

	"github.com/itumor/proofmill/factory/config"
)

// Env is what a subcommand gets.
type Env struct {
	Config *config.Config
	Data   string // folder with the audit log and one folder per route
	Actor  string
	Role   string

	File string                         // the settings file, or "" when Config comes from somewhere else
	Load func() (*config.Config, error) // reads File again, with the start flags
}

type Command struct {
	Help string
	Run  func(ctx context.Context, e Env, args []string) error

	NoConfig bool // it needs no settings file, and gets empty settings
}

// All holds every added subcommand by name. Fill it in an init function.
var All = map[string]Command{}

// None refuses words behind a command that takes none. Ignored, a misspelled flag would still do the work.
func None(args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("this command does not know %q", args[0])
	}
	return nil
}
