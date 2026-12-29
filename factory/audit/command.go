package audit

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/itumor/proofmill/factory/command"
)

func init() {
	command.All["audit-export"] = command.Command{Help: "print records as JSON lines: --from 1 --limit 1000", Run: export}
	command.All["audit-otlp"] = command.Command{Help: "send finished runs to features.audit.otlp as OpenTelemetry traces", Run: otlp}
}

func export(_ context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("audit-export", flag.ContinueOnError)
	from := fs.Int("from", 1, "first record")
	limit := fs.Int("limit", 1000, "number of records")
	if err := fs.Parse(args); err != nil {
		return err
	}
	recs, next, err := Export(File(e.Data), *from, *limit)
	if err != nil {
		return err
	}
	out := json.NewEncoder(os.Stdout)
	for _, r := range recs {
		if err := out.Encode(r); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "next: --from %d\n", next)
	return nil
}

func otlp(ctx context.Context, e command.Env, args []string) error {
	if err := command.None(args); err != nil {
		return err
	}
	endpoint, _ := e.Config.Feature("audit").Settings["otlp"].(string)
	if endpoint == "" {
		return errors.New("features.audit.otlp has no address, for example http://127.0.0.1:4318")
	}
	n, err := SendNew(ctx, endpoint, e.Data)
	if err == nil {
		fmt.Printf("%d runs sent\n", n)
	}
	return err
}

// SendNew sends what was not sent before. The position is in a file of the data folder. After a
// crash a run can be sent twice, with the same trace number.
func SendNew(ctx context.Context, endpoint, data string) (int, error) {
	file := filepath.Join(data, "otlp-position")
	b, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	after, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	n, last, err := Send(ctx, endpoint, File(data), after)
	if err != nil {
		return 0, err
	}
	return n, os.WriteFile(file, []byte(strconv.Itoa(last)), 0o600)
}
