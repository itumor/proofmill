package trace

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itumor/proofmill/factory/command"
)

func init() {
	command.All["open"] = command.Command{Help: "open what Claude Code did for a job, on this computer: open <job> [--role writer] [--terminal]", Run: run}
}

func run(ctx context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	role := fs.String("role", "writer", "whose work: planner, writer or reviewer")
	terminal := fs.Bool("terminal", false, "open it in this terminal, and not in Claude Desktop")
	if len(args) == 0 {
		return errors.New("open needs the name of a job, such as open SHOP-12")
	}
	name := ""
	if !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if name == "" && fs.NArg() == 1 {
		name = fs.Arg(0)
	} else if name == "" || fs.NArg() > 0 {
		return errors.New("open takes the name of one job")
	}
	home := os.Getenv("CLAUDE_CONFIG_DIR")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		home = filepath.Join(user, ".claude")
	}
	id, dir, err := session(e.Data, home, name, *role)
	if err != nil {
		return err
	}
	argv := []string{"claude", "--resume", id}
	if !*terminal {
		argv = []string{"claude", "--desktop", "--resume", id}
	}
	fmt.Fprintf(os.Stderr, "This is the work of a model on the text of a ticket and of a repo. Read it as such: what you start in this session runs with your own rights.\nfolder: %s\n", dir)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = dir, os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return errors.New("the program claude is not on this computer: install Claude Code first")
		}
		if !*terminal {
			return fmt.Errorf("Claude Desktop did not take the session (%w). Try it again with --terminal", err)
		}
		return err
	}
	return nil
}

// session puts the transcript where Claude Code looks for it and returns the working folder: an empty
// one of its own for this job, so that no setting and no hook of a repo starts with the session. A
// session that is there already stays as it is, because the person may have gone on with it.
func session(data, home, name, role string) (id, dir string, err error) {
	id, b, err := load(data, name, role)
	if errors.Is(err, fs.ErrNotExist) {
		var have []string
		for _, s := range Transcripts(data, name) {
			have = append(have, s.Role)
		}
		return "", "", fmt.Errorf("the data folder %s has no transcript of the %s of %s (it has: %s). Only the harness claude-code leaves one, and limits.transcript_days says how long it stays",
			data, role, name, cmp.Or(strings.Join(have, ", "), "none"))
	} else if err != nil {
		return "", "", fmt.Errorf("the transcript cannot be opened: %w", err)
	}
	if dir, err = filepath.Abs(filepath.Join(data, "open", name+"-"+role)); err != nil {
		return "", "", err
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil { // Claude Code names the folder by its real path
		return "", "", err
	}
	project := dashes(dir)
	if len(project) > 200 { // Claude Code shortens such a name in a way of its own
		return "", "", fmt.Errorf("the path %s is too long for Claude Code: copy the data folder to a shorter one and name it with --data", dir)
	}
	to := filepath.Join(home, "projects", project, id+".jsonl")
	if err = os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return "", "", err
	}
	f, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return id, dir, nil
	} else if err != nil {
		return "", "", err
	}
	_, err = f.Write(talk(b))
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(to) // half of one that this call made
		return "", "", err
	}
	return id, dir, nil
}

// talk is the conversation without the rest: no waiting prompt, no saved file that a rewind would
// write, and no permission mode of the sandbox, where everything was allowed.
func talk(b []byte) []byte {
	var out bytes.Buffer
	for line := range bytes.Lines(b) {
		var v map[string]json.RawMessage
		var kind string
		if json.Unmarshal(line, &v) != nil || json.Unmarshal(v["type"], &kind) != nil || !slices.Contains([]string{"user", "assistant", "system", "attachment"}, kind) {
			continue
		}
		delete(v, "permissionMode")
		if line, err := json.Marshal(v); err == nil {
			out.Write(append(line, '\n'))
		}
	}
	return out.Bytes()
}

// dashes is the name that Claude Code gives the sessions of a folder. It counts in UTF-16.
func dashes(dir string) string {
	var out strings.Builder
	for _, r := range dir {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9':
			out.WriteRune(r)
		case r > 0xFFFF:
			out.WriteString("--")
		default:
			out.WriteByte('-')
		}
	}
	return out.String()
}
