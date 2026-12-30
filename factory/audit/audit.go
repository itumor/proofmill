// Package audit keeps an append-only log in which each record contains the hash of the one before,
// and enforces the limits on money while a job runs (feature 12).
package audit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type Record struct {
	Seq    int             `json:"seq"`
	Prev   string          `json:"prev"`
	At     string          `json:"at"`
	Actor  string          `json:"actor"`
	Action string          `json:"action"`
	Job    string          `json:"job"`
	Detail json.RawMessage `json:"detail"`
	Hash   string          `json:"hash,omitempty"`
}

func (r Record) sum() string {
	r.Hash = ""
	b, _ := json.Marshal(r)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Log is a JSON Lines file. Several processes may write to it: each write takes a lock and first
// reads what the others added.
// ponytail: the whole file is read on open; move it to a database when that takes too long.
type Log struct {
	mu    sync.Mutex
	path  string // empty: the log lives in memory only, see Discard
	last  Record
	size  int64 // bytes of the file that are read and checked
	spent spent
}

// File returns the log of a data folder. Every command uses the same one.
func File(data string) string { return filepath.Join(data, "audit.jsonl") }

// Open refuses a log that is already damaged.
func Open(path string) (*Log, error) {
	l := &Log{path: path}
	recs, size, err := read(path)
	if err != nil {
		return nil, err
	}
	if bad, problem := chain(Record{}, recs); problem != "" {
		return nil, fmt.Errorf("audit log %s: record %d %s", path, bad, problem)
	}
	l.take(recs, size)
	return l, nil
}

// Discard returns a log that keeps nothing. It is for a factory that runs with audit switched off:
// limits on money still work inside one process.
func Discard() *Log { return &Log{} }

func (l *Log) take(recs []Record, size int64) {
	for _, r := range recs {
		l.spent.add(r)
	}
	if len(recs) > 0 {
		l.last = recs[len(recs)-1]
	}
	l.size = size
}

func (l *Log) Append(actor, action, job string, detail any) (Record, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.append(actor, action, job, detail)
}

func (l *Log) append(actor, action, job string, detail any) (Record, error) {
	d, err := json.Marshal(detail)
	if err != nil {
		return Record{}, err
	}
	next := func() (Record, []byte, error) {
		// A wrong byte would read back as another character, and the whole log would count as changed.
		valid := func(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }
		r := Record{Seq: l.last.Seq + 1, Prev: l.last.Hash, At: time.Now().UTC().Format(time.RFC3339Nano),
			Actor: valid(actor), Action: valid(action), Job: valid(job), Detail: d}
		r.Hash = r.sum()
		line, err := json.Marshal(r)
		return r, append(line, '\n'), err
	}
	if l.path == "" {
		r, _, err := next()
		if err == nil {
			l.take([]Record{r}, 0)
		}
		return r, err
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return Record{}, err
	}
	defer f.Close()
	if err := lock(f); err != nil {
		return Record{}, err
	}
	if err := l.catchUp(f); err != nil {
		return Record{}, err
	}
	r, line, err := next()
	if err != nil {
		return Record{}, err
	}
	// A half-written last line was never acknowledged to anybody, so the new record replaces it.
	if err := f.Truncate(l.size); err != nil {
		return Record{}, err
	}
	if _, err := f.WriteAt(line, l.size); err != nil {
		return Record{}, err
	}
	if err := f.Sync(); err != nil {
		return Record{}, err
	}
	l.take([]Record{r}, l.size+int64(len(line)))
	return r, nil
}

// catchUp reads the records that other processes added.
func (l *Log) catchUp(f *os.File) error {
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if end < l.size {
		return fmt.Errorf("audit log %s became shorter while it was in use", l.path)
	}
	b := make([]byte, end-l.size)
	if _, err := f.ReadAt(b, l.size); err != nil && err != io.EOF {
		return err
	}
	recs, n := parse(b, l.last)
	if bad, problem := chain(l.last, recs); problem != "" {
		return fmt.Errorf("audit log %s: record %d %s", l.path, bad, problem)
	}
	l.take(recs, l.size+n)
	return nil
}

// refresh reads what other processes added and returns the money spent today, and whether it holds an estimate.
func (l *Log) refresh() (usd float64, guess bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.path == "" {
		return l.today().usd, l.today().guess, nil
	}
	f, err := os.Open(l.path)
	if errors.Is(err, fs.ErrNotExist) && l.size == 0 {
		return l.today().usd, l.today().guess, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	err = l.catchUp(f) // first, because it changes what today returns
	return l.today().usd, l.today().guess, err
}

// Checkpoint returns the position to store outside this file.
func (l *Log) Checkpoint() (int, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last.Seq, l.last.Hash
}

// Records returns every record of this log.
func (l *Log) Records() ([]Record, error) { return Read(l.path) }

// Read returns every record of the log at path. It fails when the chain is broken, so nobody
// decides on a log that was changed.
func Read(path string) ([]Record, error) {
	recs, _, err := read(path)
	if err != nil {
		return nil, err
	}
	if bad, problem := chain(Record{}, recs); problem != "" {
		return nil, fmt.Errorf("audit log %s: record %d %s", path, bad, problem)
	}
	return recs, nil
}

func read(path string) ([]Record, int64, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	recs, n := parse(b, Record{})
	return recs, n, nil
}

// parse returns the records of all complete lines and the number of bytes they use. A line that is
// not exactly what Append writes becomes a record without a hash, which chain reports as changed.
func parse(b []byte, last Record) ([]Record, int64) {
	var out []Record
	var n int64
	for {
		line, rest, ok := bytes.Cut(b, []byte("\n"))
		if !ok {
			return out, n
		}
		var r Record
		err := json.Unmarshal(line, &r)
		if same, _ := json.Marshal(r); err != nil || !bytes.Equal(same, line) {
			r = Record{Seq: last.Seq + 1, Prev: last.Hash}
		}
		out, last, b = append(out, r), r, rest
		n += int64(len(line)) + 1
	}
}

func chain(last Record, recs []Record) (int, string) {
	for _, r := range recs {
		if r.Seq != last.Seq+1 || r.Prev != last.Hash {
			return last.Seq + 1, "removed"
		}
		if r.Hash == "" || r.sum() != r.Hash {
			return r.Seq, "changed"
		}
		last = r
	}
	return 0, ""
}

// Verify checks the chain and then compares it with a checkpoint from outside the file.
// It returns the first bad record and "changed", "removed" or "truncated"; "" means valid.
func Verify(path string, seq int, hash string) (int, string, error) {
	recs, _, err := read(path)
	if err != nil {
		return 0, "", err
	}
	if bad, problem := chain(Record{}, recs); problem != "" {
		return bad, problem, nil
	}
	if len(recs) < seq {
		return len(recs) + 1, "truncated", nil
	}
	if seq > 0 && recs[seq-1].Hash != hash {
		return seq, "changed", nil
	}
	return 0, "", nil
}

// Export returns at most limit records from number from on, and the number to continue with.
func Export(path string, from, limit int) ([]Record, int, error) {
	recs, err := Read(path)
	if err != nil {
		return nil, 0, err
	}
	from = max(from, 1)
	if from > len(recs) || limit < 1 {
		return nil, from, nil
	}
	recs = recs[from-1:]
	recs = recs[:min(limit, len(recs))]
	return recs, from + len(recs), nil
}

// Missing is the error for a job that has no such record. People know the number of a ticket, but a
// job is called after project and number, so the error names the jobs that they may mean.
func Missing(recs []Record, job, what string) error {
	var like []string
	for _, r := range recs {
		same := strings.EqualFold(r.Job, job) || strings.HasSuffix(strings.ToLower(r.Job), "-"+strings.ToLower(job))
		if job != "" && r.Job != job && same && !strings.Contains(r.Job, ":") && !slices.Contains(like, r.Job) {
			like = append(like, r.Job)
		}
	}
	hint := ""
	if len(like) > 0 {
		hint = ", did you mean " + strings.Join(like[max(len(like)-5, 0):], " or ") + "?"
	}
	return fmt.Errorf("job %s has no %s in the audit log%s", job, what, hint)
}
