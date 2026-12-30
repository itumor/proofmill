package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSchema(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func TestRunCompares(t *testing.T) {
	t.Parallel()

	const conn = `{"properties":{"conn":{"required":["url"],"properties":{"url":{"type":"string"}}}}}`
	const conditional = `{"properties":{"kind":{},"path":{}},"allOf":[{"if":{"properties":{"kind":{"enum":["file","dir"]}}},"then":{"required":["path"]}}]}`

	tests := []struct {
		name    string
		old     string
		current string
		want    []string
	}{
		{
			name:    "removed required property",
			old:     `{"required":["a","b"],"properties":{"a":{},"b":{}}}`,
			current: `{"required":["a"],"properties":{"a":{}}}`,
			want:    []string{"removed required property b"},
		},
		{
			name:    "removed nested required property",
			old:     conn,
			current: `{"properties":{"conn":{"properties":{}}}}`,
			want:    []string{"removed required property conn.url"},
		},
		{
			name:    "removed parent of a required property",
			old:     conn,
			current: `{"properties":{}}`,
			want:    []string{"removed required property conn.url"},
		},
		{
			name:    "property forbidden by false",
			old:     conn,
			current: `{"properties":{"conn":{"properties":{"url":false}}}}`,
			want:    []string{"removed required property conn.url"},
		},
		{
			name:    "property still required but no longer declared",
			old:     conn,
			current: `{"properties":{"conn":{"required":["url"],"properties":{}}}}`,
			want:    []string{"removed required property conn.url"},
		},
		{
			name:    "removed property that a condition requires",
			old:     conditional,
			current: `{"properties":{"kind":{}}}`,
			want:    []string{"removed required property path"},
		},
		{
			name:    "removed enum value",
			old:     `{"properties":{"list":{"items":{"enum":["alpha","beta"]}}}}`,
			current: `{"properties":{"list":{"items":{"enum":["alpha"]}}}}`,
			want:    []string{`removed enum value list[] "beta"`},
		},
		{
			name:    "removed enum value under each kind of nesting",
			old:     `{"enum":[1,"1"],"anyOf":[{"additionalProperties":{"enum":["x"]}}],"patternProperties":{"^p":{"enum":["<y>"]}},"propertyNames":{"enum":["n"]},"prefixItems":[{"enum":[null]}]}`,
			current: `{"enum":["1"]}`,
			want: []string{
				"removed enum value (root) 1",
				`removed enum value * "x"`,
				`removed enum value /^p/ "<y>"`,
				`removed enum value <name> "n"`,
				"removed enum value [0] null",
			},
		},
		{
			name:    "removed values in definitions",
			old:     `{"$defs":{"start.in":{"required":["image"],"properties":{"image":{}}},"used":{"enum":["a","b"]}},"properties":{"p":{"$ref":"#/$defs/used"}}}`,
			current: `{"$defs":{"start.in":{}},"properties":{"p":{"enum":["a"]}}}`,
			want:    []string{"removed required property $defs.start.in.image", `removed enum value p "b"`},
		},

		{
			name:    "added optional property",
			old:     `{"required":["a"],"properties":{"a":{}}}`,
			current: `{"required":["a"],"properties":{"a":{},"b":{"enum":["x"]}}}`,
		},
		{
			name:    "required property became optional",
			old:     conn,
			current: `{"properties":{"conn":{"properties":{"url":{"type":"string"}}}}}`,
		},
		{
			name:    "added enum value and changed order",
			old:     `{"enum":["a",{"x":1,"y":2}]}`,
			current: `{"enum":["b",{"y":2,"x":1},"a"]}`,
		},
		{
			name:    "enum became a const",
			old:     `{"enum":["a"]}`,
			current: `{"const":"a"}`,
		},
		{
			name:    "enum moved into a branch",
			old:     `{"enum":["a","b"]}`,
			current: `{"anyOf":[{"type":"object"},{"enum":["a","b"]}]}`,
		},
		{
			name:    "changed condition",
			old:     conditional,
			current: strings.Replace(conditional, `"file","dir"`, `"file"`, 1),
		},
		{
			name:    "recursive reference",
			old:     `{"enum":["a"],"properties":{"child":{"$ref":"#"}}}`,
			current: `{"enum":["a"],"properties":{"child":{"$ref":"#"}}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			args := []string{writeSchema(t, "old.json", tt.old), writeSchema(t, "new.json", tt.current)}

			status := run(args, &stdout, &stderr)

			wantStatus, wantOut := 0, ""
			if len(tt.want) > 0 {
				wantStatus, wantOut = 1, strings.Join(tt.want, "\n")+"\n"
			}
			if status != wantStatus {
				t.Errorf("run() = %d, want %d; stderr: %s", status, wantStatus, &stderr)
			}
			if got := stdout.String(); got != wantOut {
				t.Errorf("run() printed %q, want %q", got, wantOut)
			}
		})
	}
}

func TestRunFactorySchemaAgainstItself(t *testing.T) {
	t.Parallel()

	const path = "../../factory.schema.json"
	c, err := readContents(path)
	if err != nil {
		t.Fatalf("readContents(%q) error = %v", path, err)
	}
	if !c.required["connections"] || !c.enums["connections.*.type"][`"github"`] {
		t.Errorf("readContents(%q) misses the required connections or the type github", path)
	}

	var stdout, stderr bytes.Buffer
	if status := run([]string{path, path}, &stdout, &stderr); status != 0 || stdout.Len() != 0 {
		t.Errorf("run() = %d, printed %q, want 0 and nothing; stderr: %s", status, &stdout, &stderr)
	}
}

func TestRunErrors(t *testing.T) {
	t.Parallel()

	valid := writeSchema(t, "valid.json", `{}`)
	tests := []struct {
		name string
		args []string
	}{
		{name: "no arguments"},
		{name: "one argument", args: []string{valid}},
		{name: "missing file", args: []string{valid, filepath.Join(t.TempDir(), "absent.json")}},
		{name: "empty file", args: []string{writeSchema(t, "empty.json", ""), valid}},
		{name: "not a schema", args: []string{writeSchema(t, "list.json", `[]`), valid}},
		{name: "keyword of the wrong type", args: []string{writeSchema(t, "bad.json", `{"required":"a"}`), valid}},
		{name: "unknown reference", args: []string{writeSchema(t, "ref.json", `{"$ref":"other.json"}`), valid}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			if status := run(tt.args, &stdout, &stderr); status != 2 {
				t.Errorf("run(%q) = %d, want 2", tt.args, status)
			}
			if stdout.Len() != 0 || stderr.Len() == 0 {
				t.Errorf("run(%q) printed %q and the error %q, want only an error", tt.args, &stdout, &stderr)
			}
		})
	}
}
