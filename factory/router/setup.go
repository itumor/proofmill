package router

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"os"
	"sync"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
	"github.com/itumor/proofmill/packs"
)

// startRecord is the record of gate.start: the decision, and the setup with which the job runs.
type startRecord struct {
	ports.Decision
	Setup string `json:"setup,omitempty"` // empty when it is not known
}

// binary is the hash of the running program, which stands for its version and its built-in prompts. It
// is empty when the file cannot be read.
var binary = sync.OnceValue(func() string {
	name, err := os.Executable()
	if err != nil {
		return ""
	}
	f, err := os.Open(name)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
})

// setup is a short hash of what decides how well a job does: the program, the models, the settings and
// the texts of the packs. Projects with the same setup share it, so it knows no names, tickets or repos of a
// route. It is empty when a part of it cannot be read, which stops no job.
func (r *Router) setup() string {
	program := binary()
	if program == "" {
		return ""
	}
	list, err := packs.Load(r.cfg.Dir, r.route.Pack)
	if err != nil {
		return ""
	}
	limits := maps.Clone(r.cfg.Limits)
	if delete(limits, "transcript_days"); len(limits) == 0 { // it changes no result
		limits = nil // the same as a file without limits
	}
	route, none := r.route, config.Route{}
	route.Name, route.From, route.To, route.CloseTicket = none.Name, none.From, none.To, none.CloseTicket
	return ledger.Print(program, r.cfg.Models, r.cfg.Further, r.cfg.Features, limits, r.cfg.ExtraProtected,
		packs.Text(list, "plan"), packs.Text(list, "write"), packs.Text(list, "review"), route)[:12]
}
