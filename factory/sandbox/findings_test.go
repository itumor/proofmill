package sandbox

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"testing"

	"github.com/itumor/proofmill/factory/ports"
)

// fed returns the files that a worker finds for r.
func fed(t *testing.T, r ports.Run) map[string]string {
	t.Helper()
	var b bytes.Buffer
	if err := feed(&b, r); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for tr := tar.NewReader(&b); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files
		} else if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[h.Name] = string(text)
	}
}

const twoFindings = `[{"file":"a.go","line":3,"severity":"major","problem":"off by \"one\"\nhere"},{"file":"b.go","line":0,"severity":"minor","problem":"a name"}]`

func TestFeedWritesFindings(t *testing.T) {
	r := job(t)
	if text, ok := fed(t, r)["job/findings.json"]; ok {
		t.Errorf("a run without findings has the file: %q", text)
	}
	r.Findings = twoFindings
	var got, want []map[string]any
	if err := json.Unmarshal([]byte(fed(t, r)["job/findings.json"]), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(twoFindings), &want); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestFeedingFindingsKeepsFeedback(t *testing.T) {
	r := job(t)
	r.Feedback = "refused: check \"review\" failed with m2: reject\n\nreview: m2\nmajor a.go:3: off by one \u00e9\n"
	before := fed(t, r)
	r.Findings = twoFindings
	after := fed(t, r)
	if before["job/feedback.txt"] != r.Feedback || after["job/feedback.txt"] != r.Feedback {
		t.Errorf("before %q, after %q, want %q", before["job/feedback.txt"], after["job/feedback.txt"], r.Feedback)
	}
	delete(after, "job/findings.json")
	if !reflect.DeepEqual(before, after) {
		t.Errorf("another file changed: %v, %v", before, after)
	}
}
