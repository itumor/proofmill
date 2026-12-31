package gates

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/gates/autonomy"
)

// darkOn lets a project run without people. The settings have to ask for it already, so that this command
// writes no file. It names every condition that is open, and then changes nothing.
func darkOn(_ context.Context, e command.Env, args []string) error {
	if len(args) != 1 {
		return errors.New(`dark-on needs the name of one project, for example: dark-on "Web shop"`)
	}
	if err := may(e, "configure"); err != nil {
		return err
	}
	i, err := autonomy.Project(e.Config, args[0])
	if err != nil {
		return err
	}
	log, err := audit.Open(audit.File(e.Data))
	if err != nil {
		return err
	}
	recs, err := log.Records()
	if err != nil {
		return err
	}
	open, err := autonomy.GoDark(e.Config, i, recs, func(action, job string, detail any) error {
		if err := os.MkdirAll(e.Data, 0o700); err != nil { // before the first run there is none
			return err
		}
		_, err := log.Append(e.Actor, action, job, detail)
		return err
	}, time.Now())
	if err != nil {
		return err
	}
	if len(open) > 0 {
		return fmt.Errorf("%s stays with a person who merges, because these conditions are open:\n  %s", args[0], strings.Join(open, "\n  "))
	}
	still := "Protected classes still wait for a person."
	if classes := e.Config.Routes[i].SecondClasses(); len(classes) > 0 {
		still = "A second review decides about " + strings.Join(classes, ", ") + ", and the other protected classes still wait for a person."
	}
	fmt.Println(args[0] + " runs without people from the next job on. " + still)
	return nil
}
