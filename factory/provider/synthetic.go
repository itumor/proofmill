package provider

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/patch"
)

// maxPairs keeps a slip of the finger from filling the disk.
const maxPairs = 1000

func init() {
	command.All["synthetic"] = command.Command{NoConfig: true, Run: synthetic,
		Help: "--seed N --count K --out DIR: write K made-up tickets with their patches into an empty folder; the same seed gives the same files"}
}

func synthetic(_ context.Context, _ command.Env, args []string) error {
	flags := flag.NewFlagSet("synthetic", flag.ContinueOnError)
	seed := flags.Uint64("seed", 1, "the same seed and count give the same files")
	count := flags.Int("count", 10, fmt.Sprintf("how many tickets, 1 to %d", maxPairs))
	out := flags.String("out", "", "folder for the files; it must be new or empty")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if err := command.None(flags.Args()); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("usage: synthetic --seed N --count K --out DIR")
	}
	files, err := generate(*seed, *count, templates)
	if err != nil {
		return err
	}
	dir, err := emptyFolder(*out)
	if err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(dir, "repo"), 0o700); err != nil {
		return err
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(f.name)), []byte(f.text), 0o600); err != nil {
			return fmt.Errorf("the folder is not complete: %w", err)
		}
	}
	fmt.Printf("tickets: %d, seed: %d, folder: %s\n", *count, *seed, dir)
	return nil
}

// template is a ticket and the patch that solves it. The patch has one hunk, which shows its whole file.
type template struct{ title, body, patch string }

var fromKit = strings.NewReplacer("times.sh", "{file}", "3 times 4", "{a} times {b}", "12", "{product}")

var templates = []template{
	{fromKit.Replace(sampleTicket.Title), fromKit.Replace(sampleTicket.Body), fromKit.Replace(samplePatch)},
	{"{file} greets nobody", "Without a name it should greet {person}.",
		"diff --git a/{file} b/{file}\n--- a/{file}\n+++ b/{file}\n@@ -1,2 +1,2 @@\n #!/bin/sh\n-echo \"Hello, $1\"\n+echo \"Hello, ${1:-{person}}\"\n"},
	{"{file} hides a failed download", "When https://example.com/{word} is away, the script still says done.",
		"diff --git a/{file} b/{file}\n--- a/{file}\n+++ b/{file}\n@@ -1,3 +1,3 @@\n #!/bin/sh\n-curl -s https://example.com/{word}\n+curl -fsS https://example.com/{word} || exit 1\n echo done\n"},
	{"{file} leaves out the last number", "It should count from 1 to {a}, but it stops one earlier.",
		"diff --git a/{file} b/{file}\n--- a/{file}\n+++ b/{file}\n@@ -1,6 +1,6 @@\n #!/bin/sh\n i=1\n-while [ \"$i\" -lt {a} ]; do\n+while [ \"$i\" -le {a} ]; do\n   echo \"$i\"\n   i=$((i + 1))\n done\n"},
}

var (
	people = []string{"Alice Example", "Bob Example", "Carol Example", "Dan Example"}
	words  = []string{"backup", "invoice", "label", "order", "price", "report", "stock"}
)

type textFile struct{ name, text string }

// generate makes the files of count tickets: the ticket as the intake reads it from a folder, its patch,
// and in the folder repo the file that the patch changes. It refuses all when one template looks real.
func generate(seed uint64, count int, from []template) ([]textFile, error) {
	if count < 1 || count > maxPairs {
		return nil, fmt.Errorf("--count must be from 1 to %d", maxPairs)
	}
	for i, t := range from { // also those that this seed does not choose
		if kind := looksReal(t.title+"\n"+t.body+"\n"+t.patch, ""); kind != "" {
			return nil, fmt.Errorf("template %d refused, nothing was written: it holds %s", i+1, kind)
		}
	}
	// Only the raw numbers of PCG are used. How rand.Rand makes a range of them could change with Go.
	source := rand.NewPCG(seed, 0)
	pick := func(list []string) string { return list[source.Uint64()%uint64(len(list))] }
	var files []textFile
	for n := 1; n <= count; n++ {
		t := from[source.Uint64()%uint64(len(from))]
		word, person := pick(words), pick(people)
		a, b := 3+source.Uint64()%97, 3+source.Uint64()%97 // from 3 on, a sum is never the product
		key, file := fmt.Sprintf("SYN-%d", n), fmt.Sprintf("%s-%d.sh", word, n)
		fill := strings.NewReplacer("{file}", file, "{word}", word, "{person}", person,
			"{a}", fmt.Sprint(a), "{b}", fmt.Sprint(b), "{product}", fmt.Sprint(a*b))
		title, body, author, change := fill.Replace(t.title), fill.Replace(t.body), pick(people), fill.Replace(t.patch)
		if kind := looksReal(title+"\n"+body+"\n"+author+"\n"+change, file); kind != "" { // the lists count too
			return nil, fmt.Errorf("ticket %s refused, nothing was written: it holds %s", key, kind)
		}
		ticket, err := json.MarshalIndent(struct {
			Key    string `json:"key"`
			Title  string `json:"title"`
			Body   string `json:"body"`
			Author string `json:"author"`
		}{key, title, body, author}, "", "  ")
		if err != nil {
			return nil, err
		}
		files = append(files, textFile{key + ".json", string(ticket) + "\n"}, textFile{key + ".patch", change},
			textFile{"repo/" + file, before(change)})
	}
	return files, nil
}

// before is the file as it was without the patch.
func before(change string) string {
	_, hunk, _ := strings.Cut(change, "\n@@ ")
	_, hunk, _ = strings.Cut(hunk, "\n")
	var b strings.Builder
	for line := range strings.Lines(hunk) {
		if line[0] != '+' {
			b.WriteString(line[1:])
		}
	}
	return b.String()
}

var (
	email  = regexp.MustCompile(`[^\s@]@[^\s@]`)
	long   = regexp.MustCompile(`[A-Za-z0-9+/_=-]{16,}`)
	named  = regexp.MustCompile(`(?i)(?:password|passwd|secret|token|api[_-]?key)["']?(?:\s*[:=]|\s+is\s)\s*\S`)
	dotted = regexp.MustCompile(`[\w-]+(?:\.[\w-]+)+`)
	ipv6   = regexp.MustCompile(`:[0-9A-Fa-f]*:`)
)

// looksReal says what in text could belong to a real person, host or account, or returns "". file is the
// one name with a dot that is no host. It never returns the text itself, which could be a secret.
// ponytail: a real name of a person, or of a host without a dot, is not seen. The lists above are the guard for those.
func looksReal(text, file string) string {
	if email.MatchString(text) {
		return "something like an email address"
	}
	if patch.FindSecret([]byte(text), nil) != "" || long.MatchString(text) || named.MatchString(text) {
		return "something like a password or a token"
	}
	if ipv6.MatchString(text) {
		return "something like an address of a machine"
	}
	for _, name := range dotted.FindAllString(text, -1) {
		if name != "example.com" && name != file {
			return "a host that is not example.com"
		}
	}
	return ""
}

// emptyFolder returns the real path of dir, and creates it when it is missing. Files in a testdata folder
// belong to tests that rely on them, so nothing is written there, also not through a symbolic link.
func emptyFolder(dir string) (string, error) {
	typed, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	path, err := filepath.EvalSymlinks(typed)
	if errors.Is(err, fs.ErrNotExist) {
		path, err = filepath.EvalSymlinks(filepath.Dir(typed))
		path = filepath.Join(path, filepath.Base(typed))
	}
	if err != nil {
		return "", fmt.Errorf("the folder above --out must exist: %w", err)
	}
	for part := range strings.SplitSeq(typed+"/"+path, "/") {
		if strings.EqualFold(part, "testdata") { // some file systems do not tell Testdata from testdata
			return "", fmt.Errorf("%s refused: it is inside a testdata folder", dir)
		}
	}
	if err := os.Mkdir(path, 0o700); err == nil || !errors.Is(err, fs.ErrExist) {
		return path, err
	}
	list, err := os.ReadDir(path)
	if err != nil {
		return "", err
	}
	if len(list) > 0 {
		return "", fmt.Errorf("%s refused: the folder is not empty", dir)
	}
	return path, nil
}
