package ports

import (
	"fmt"
	"time"
)

// PauseInterval is after what time a model is asked again when its usage limit named no end.
var PauseInterval = 15 * time.Minute

// Pause is the error of a run that a usage limit of its model stopped, or that did not start because of
// one. The step is fine, so it runs again after the limit, and that is no try of the job.
type Pause struct {
	Model string
	Until time.Time // zero: nobody knows, so PauseInterval counts
}

func (p *Pause) Error() string {
	if p.Until.IsZero() {
		return fmt.Sprintf("the model %s reached its usage limit", p.Model)
	}
	return fmt.Sprintf("the model %s reached its usage limit and is asked again at %s", p.Model, p.Until.UTC().Format(time.RFC3339))
}
