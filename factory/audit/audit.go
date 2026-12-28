// Package audit keeps an append-only log in which each record contains the hash of the one before.
package audit

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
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

// Log is a JSON Lines file. ponytail: one process, whole file read on open; move it to the
// database when the router gets one.
type Log struct {
	mu   sync.Mutex
	path string
	last Record
}

// Open refuses a log that is already damaged.
func Open(path string) (*Log, error) {
	l := &Log{path: path}
	recs, err := l.Records()
	if err != nil {
		return nil, err
	}
	if bad, problem := chain(recs); problem != "" {
		return nil, fmt.Errorf("audit log %s: record %d %s", path, bad, problem)
	}
	if len(recs) > 0 {
		l.last = recs[len(recs)-1]
	}
	return l, nil
}

func (l *Log) Append(actor, action, job string, detail any) (Record, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	d, err := json.Marshal(detail)
	if err != nil {
		return Record{}, err
	}
	r := Record{Seq: l.last.Seq + 1, Prev: l.last.Hash, At: time.Now().UTC().Format(time.RFC3339Nano),
		Actor: actor, Action: action, Job: job, Detail: d}
	r.Hash = r.sum()
	line, err := json.Marshal(r)
	if err != nil {
		return Record{}, err
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return Record{}, err
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return Record{}, err
	}
	if err := f.Sync(); err != nil {
		return Record{}, err
	}
	l.last = r
	return r, nil
}

// Checkpoint returns the position to store outside this file.
func (l *Log) Checkpoint() (int, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last.Seq, l.last.Hash
}

func (l *Log) Records() ([]Record, error) {
	f, err := os.Open(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Record
	s := bufio.NewScanner(f)
	s.Buffer(nil, 16<<20)
	for s.Scan() {
		var r Record
		if err := json.Unmarshal(s.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("audit log %s: line %d is not a record", l.path, len(out)+1)
		}
		out = append(out, r)
	}
	return out, s.Err()
}

func chain(recs []Record) (int, string) {
	prev := ""
	for i, r := range recs {
		if r.Seq != i+1 || r.Prev != prev {
			return i + 1, "removed"
		}
		if r.sum() != r.Hash {
			return i + 1, "changed"
		}
		prev = r.Hash
	}
	return 0, ""
}

// Verify checks the chain and then compares it with a checkpoint from outside the file.
// It returns the first bad record and "changed", "removed" or "truncated"; "" means valid.
func Verify(path string, seq int, hash string) (int, string, error) {
	recs, err := (&Log{path: path}).Records()
	if err != nil {
		return 0, "", err
	}
	if bad, problem := chain(recs); problem != "" {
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
