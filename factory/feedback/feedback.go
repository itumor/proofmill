// Package feedback groups what people wrote about a product, so that a person can read it by theme. It
// has no way to a ticket, a plan or a model: feedback is not work by itself.
package feedback

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/results"
)

func init() {
	command.All["feedback"] = command.Command{Help: "DIR: group the .txt and .md files of a folder by the words they share; only reads, creates no ticket and asks no model",
		Run: func(_ context.Context, _ command.Env, args []string) error {
			if len(args) != 1 || strings.HasPrefix(args[0], "-") {
				return errors.New("feedback needs one folder with .txt or .md files, and nothing else")
			}
			return show(os.Stdout, args[0])
		}}
}

// maxSize is the size of the largest file that counts as one piece of feedback.
const maxSize = 1 << 20

// chatter are words of three letters or more that say nothing about the theme of a text. Shorter words never count.
// ponytail: English only. Feedback in another language is grouped by its everyday words until it has a list of its own.
var chatter = strings.Fields(`about after again all also always and any anyone are aren because been before being but can cannot
	could couldn did didn does doesn doing done don each even ever every for from get gets getting give good got great had has have hello her here
	him his how into isn its just let like made make makes many may maybe more most much must need needs never new nice not now
	off often once one only other our out over own please really same say see she should shouldn since some still such sure take than
	thank thanks that the their them then there these they thing things think this those time too try trying under until use
	used user users using very via want wants was wasn way well went were what when where which while who why will with without won
	work works would wouldn yes yet you your`)

// remark is one file of feedback. Its text is data: only single words of it are ever printed.
type remark struct {
	file  string
	words map[string]bool
}

type theme struct {
	name  string
	files []string
}

// show prints the groups of a folder. Folders inside it are not read.
func show(w io.Writer, dir string) error {
	list, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("cannot read the feedback folder: %w", err)
	}
	var remarks []remark
	var refused []string
	for _, entry := range list {
		if ext := strings.ToLower(filepath.Ext(entry.Name())); entry.IsDir() || ext != ".txt" && ext != ".md" || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		r, err := readRemark(dir, entry)
		if err != nil {
			refused = append(refused, results.Plain(fmt.Sprintf("%s refused: %v", entry.Name(), err)))
			continue
		}
		remarks = append(remarks, r)
	}
	if len(remarks)+len(refused) == 0 { // an empty list would look like a valid answer
		return fmt.Errorf("there is no .txt or .md file in %s", dir)
	}
	themes, alone := group(remarks)
	lines := []string{fmt.Sprintf("items: %d, groups: %d, in no group: %d, refused: %d", len(remarks), len(themes), len(alone), len(refused))}
	for _, t := range themes {
		lines = append(lines, fmt.Sprintf("%s  items: %d", t.name, len(t.files)))
		for _, f := range t.files {
			lines = append(lines, "  "+results.Plain(f))
		}
	}
	if len(alone) > 0 {
		lines = append(lines, "in no group")
		for _, f := range alone {
			lines = append(lines, "  "+results.Plain(f))
		}
	}
	_, err = fmt.Fprintln(w, strings.Join(append(lines, refused...), "\n"))
	return err
}

func readRemark(dir string, entry os.DirEntry) (remark, error) {
	r := remark{file: entry.Name(), words: map[string]bool{}}
	if !entry.Type().IsRegular() { // a link can lead out of the folder
		return r, errors.New("it is no regular file")
	}
	f, err := os.Open(filepath.Join(dir, entry.Name()))
	if err != nil {
		return r, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return r, err
	}
	text := string(b)
	switch {
	case len(b) > maxSize:
		return r, fmt.Errorf("it is larger than %d bytes", maxSize)
	case !utf8.ValidString(text):
		return r, errors.New("its text is not UTF-8")
	case !strings.ContainsFunc(text, func(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) }):
		return r, errors.New("it has no text")
	}
	for _, word := range strings.FieldsFunc(strings.ToLower(text), func(c rune) bool {
		return !unicode.IsLetter(c) && !unicode.IsDigit(c) && !unicode.IsMark(c)
	}) {
		one := singular(word)
		if utf8.RuneCountInString(word) >= 3 && !slices.Contains(chatter, word) && !slices.Contains(chatter, one) && strings.ContainsFunc(word, unicode.IsLetter) {
			r.words[one] = true
		}
	}
	return r, nil
}

// singular makes "crashes", "replies" and "invoices" the same words as "crash", "reply" and "invoice".
// ponytail: rules for the usual endings; "caches" and "cache" stay two words. A list of exceptions if that matters.
func singular(word string) string {
	for _, end := range []string{"shes", "ches", "sses", "xes"} {
		if strings.HasSuffix(word, end) {
			return strings.TrimSuffix(word, "es")
		}
	}
	if len(word) > 4 && strings.HasSuffix(word, "ies") {
		return strings.TrimSuffix(word, "ies") + "y"
	}
	if len(word) < 4 || strings.HasSuffix(word, "ss") || strings.HasSuffix(word, "us") || strings.HasSuffix(word, "is") {
		return word
	}
	return strings.TrimSuffix(word, "s")
}

// group takes the word that says most about the items that are left, makes a group of all that hold it,
// and starts again. So every item is in one group at most, and all items of a group share a word.
func group(left []remark) (themes []theme, alone []string) {
	all := float64(len(left))
	in := count(left)
	for {
		best, most := "", -1.0
		now := count(left)
		for _, word := range slices.Sorted(maps.Keys(now)) {
			// A word that nearly every item holds, such as the name of the product, comes last.
			if score := float64(now[word]) * math.Log(all/float64(in[word])); now[word] > 1 && score > most {
				best, most = word, score
			}
		}
		if best == "" {
			break
		}
		var same, rest []remark
		for _, r := range left {
			if r.words[best] {
				same = append(same, r)
			} else {
				rest = append(rest, r)
			}
		}
		t := theme{name: name(same, in)}
		for _, r := range same {
			t.files = append(t.files, r.file)
		}
		themes, left = append(themes, t), rest
	}
	slices.SortStableFunc(themes, func(a, b theme) int { return cmp.Compare(len(b.files), len(a.files)) })
	for _, r := range left {
		alone = append(alone, r.file)
	}
	return themes, alone
}

// count says how many items hold each word.
func count(items []remark) map[string]int {
	n := map[string]int{}
	for _, r := range items {
		for word := range r.words {
			n[word]++
		}
	}
	return n
}

// name is up to three words that most items of a group share. Of two such words, the one that is rarer in
// the whole folder says more.
func name(items []remark, in map[string]int) string {
	n := count(items)
	words := slices.SortedFunc(maps.Keys(n), func(a, b string) int {
		return cmp.Or(cmp.Compare(n[b], n[a]), cmp.Compare(in[a], in[b]), cmp.Compare(a, b))
	})
	words = slices.DeleteFunc(words, func(word string) bool { return n[word] < 2 })
	return strings.Join(words[:min(3, len(words))], ", ")
}
