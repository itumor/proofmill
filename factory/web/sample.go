package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/results"
)

// waitingSamples returns the first picked jobs without an answer, of one project or of all, and how many
// more there are. They stay until somebody answers, however old they are.
func waitingSamples(jobs []*results.Job, project string) (list []*results.Job, more int) {
	for _, j := range results.Unjudged(jobs) {
		if project == "" || strings.EqualFold(project, j.Project) {
			list = append(list, j)
		}
	}
	n := min(len(list), results.Shown)
	return list[:n], len(list) - n
}

// judge writes what a person found in a sample. The route asks for the right to cancel, as for a revert.
func (s *server) judge(v *visit) {
	// One answer after the other, and each sees the one before.
	s.answering.Lock()
	defer s.answering.Unlock()
	recs, err := s.log.Records()
	if err != nil {
		s.fail(v.w, err)
		return
	}
	var broken error
	err = autonomy.Judge(recs, func(action, job string, detail any) error {
		_, broken = s.log.Append(v.who.ID, action, job, detail)
		return broken
	}, v.r.PostFormValue("job"), autonomy.Judged{Answer: v.r.PostFormValue("answer"), Kind: v.r.PostFormValue("kind")})
	switch {
	case broken != nil:
		s.fail(v.w, broken)
	case errors.Is(err, autonomy.ErrAnswer):
		s.say(v.w, http.StatusBadRequest, clean(err))
	case err != nil:
		s.say(v.w, http.StatusConflict, clean(err))
	default:
		http.Redirect(v.w, v.r, "/results", http.StatusSeeOther)
	}
}
