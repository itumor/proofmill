package config

// Rollout returns the shares of traffic of features.rollout in percent, in the order of its steps.
func (c *Config) Rollout() []float64 {
	steps, _ := c.Feature("rollout").Settings["steps"].([]any)
	var out []float64
	for _, x := range steps {
		step, _ := x.(map[string]any)
		share, _ := number(step["share"])
		out = append(out, share)
	}
	return out
}

// rolloutProblems finds mistakes in the steps, also while the feature is off, so that a person knows
// them before a release starts.
func (c *Config) rolloutProblems(add func(format string, a ...any)) {
	steps := c.Rollout()
	if len(steps) == 0 {
		if c.Feature("rollout").On {
			add("Rollout is on, but it has no steps.")
		}
		return
	}
	for i, share := range steps {
		if share <= 0 || share > 100 {
			add("Rollout step %d has a share of %v%%, but a share must be above 0%% and at most 100%%.", i+1, share)
		} else if i > 0 && share <= steps[i-1] {
			add("Rollout step %d has a share of %v%%, but it must be above the %v%% of step %d.", i+1, share, steps[i-1], i)
		}
	}
	if last := steps[len(steps)-1]; last < 100 {
		add("Rollout ends at %v%%, but the last step must be 100%%.", last)
	}
}
