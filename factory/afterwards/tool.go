package afterwards

import (
	"context"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/mcp"
)

func init() {
	mcp.Add(mcp.Tool{Name: "undo_job", Action: "start", Args: []string{"job"}, Description: "Open a draft request that reverts each merged request of a job. A person decides about the merge.",
		Run: func(ctx context.Context, e command.Env, a map[string]string) (any, error) {
			return Undo(ctx, e, a["job"], false)
		}})
}
