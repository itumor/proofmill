package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

func place(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, f := range files {
		f = filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// doctor names what is wrong with the numbers in the current folder, and says nothing when they run in order.
func TestDoctorNamesMigrationNumbers(t *testing.T) {
	for _, c := range []struct {
		files []string
		want  []string
	}{
		{[]string{"0001_init.sql", "0002_users.sql", "0003_orders.sql"}, nil},
		{[]string{"0001_init.sql", "0003_orders.sql"}, []string{"migration gap: 0002 is missing in db/migrations"}},
		{[]string{"0001_init.sql", "0002_users.sql", "0002_orders.sql"}, []string{"migration duplicate: 0002 is used by 0002_orders.sql, 0002_users.sql in db/migrations"}},
	} {
		root := t.TempDir()
		for _, f := range c.files {
			place(t, root, "db/migrations/"+f)
		}
		t.Chdir(root)
		out, err := os.Create(filepath.Join(t.TempDir(), "out"))
		if err != nil {
			t.Fatal(err)
		}
		was := os.Stdout
		os.Stdout = out
		doctor(t.Context(), &config.Config{}, filepath.Join(root, "data"), true) // it has other problems
		os.Stdout = was
		out.Close()
		said, err := os.ReadFile(out.Name())
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for line := range strings.Lines(string(said)) {
			if strings.Contains(line, "migration") {
				got = append(got, strings.TrimSpace(line))
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%v: %q, want %q", c.files, got, c.want)
		}
	}
}

func TestMisnumbered(t *testing.T) {
	for files, want := range map[string]string{
		"":                                  "",
		"0001.up.sql 0001.down.sql":         "", // two files of one migration
		"1_a.up.sql 1_a.down.sql 2_b.sql":   "",
		"1_a_up.sql 1_a_down.sql":           "",
		"0002_b.ts 0002_b.js":               "", // the same one, compiled
		"0007_all.py 0008_x.py __init__.py": "",
		"0001_squashed_0004_b.py 0005_c.py": "",
		"0001_a.py 0001_squashed_0002_b.py 0002_b.py 0003_c.py":       "", // beside the files that it replaces
		"0001_squashed_0004_b.py 0006_c.py":                           "migration gap: 0005 is missing",
		"0001_a.go 0001_a_test.go":                                    "",
		"V1__a.sql V2_1__b.sql V2.2__c.sql V3__d.sql":                 "",
		"V1__a.sql V3_1__b.sql":                                       "migration gap: 2 is missing",
		"20261230_01_a.sql 20261230_02_b.sql":                         "",
		"261228_a.sql 261230_b.sql":                                   "",
		"000001_a.up.sql 000003_b.up.sql":                             "migration gap: 000002 is missing",
		"98_a.sql 101_b.sql":                                          "migration gap: 99 to 100 are missing",
		"097_a.sql 100_b.sql":                                         "migration gap: 098 to 099 are missing",
		"1.0_a.sql 1.1_b.sql 2.0_c.sql":                               "",
		"1.1_a.sql 1.1_b.sql":                                         "migration duplicate: 1.1 is used by 1.1_a.sql, 1.1_b.sql",
		"V2_1__a.sql V2.1__b.sql":                                     "migration duplicate: 2.1 is used by V2_1__a.sql, V2.1__b.sql",
		"0001.2fa.sql 0002_b.sql":                                     "",
		"00000001_a.sql 00000002_2fa.sql 00000003_c.sql":              "",
		"V1__a.sql V1_1__b.sql V1_2__c.sql V2__d.sql R__view.sql":     "",
		"20260101120000_a.rb 20260305090000_b.rb":                     "", // times have gaps
		"2026_01_01_000000_a.php 2026_03_05_000000_b.php":             "",
		"0001_a.sql 0003_notes.md":                                    "",
		"0001_a.sql 0002_b.sql 0006_c.sql":                            "migration gap: 0003 to 0005 are missing",
		"9_a.sql 11_b.sql":                                            "migration gap: 10 is missing",
		"V1__a.sql V3__b.sql":                                         "migration gap: 2 is missing",
		"0001_a.sql 001_b.sql":                                        "migration duplicate: 0001 is used by 0001_a.sql, 001_b.sql",
		"0001.a.sql 0001.b.sql":                                       "migration duplicate: 0001 is used by 0001.a.sql, 0001.b.sql",
		"20260101120000_a.rb 20260101120000_b.rb":                     "migration duplicate: 20260101120000 is used by 20260101120000_a.rb, 20260101120000_b.rb",
		"99999999999999999999999_a.sql 99999999999999999999999_b.sql": "",
	} {
		if got := strings.Join(misnumbered(strings.Fields(files)), "; "); got != want {
			t.Errorf("%s: %q, want %q", files, got, want)
		}
	}
}

func TestMigrationFolders(t *testing.T) {
	root := t.TempDir()
	gap := func(folder string) []string { return []string{folder + "/1_a.sql", folder + "/3_b.sql"} }
	for _, folder := range []string{"a/migrations", "b/migrate", "c/migrations/postgres"} {
		place(t, root, gap(folder)...)
	}
	for _, folder := range []string{"notes", "data/job/migrations", ".git/migrations", "node_modules/x/migrations", "vendor/x/migrations", "testdata/migrations", "venv/lib/python3/site-packages/x/migrations", "dist/migrations"} {
		place(t, root, gap(folder)...)
	}
	want := []string{"migration gap: 2 is missing in a/migrations", "migration gap: 2 is missing in b/migrate", "migration gap: 2 is missing in c/migrations/postgres"}
	if got := migrationLines(t.Context(), root, filepath.Join(root, "data")); !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}

	place(t, root, "a/migrations/5_\x1b[2J.sql", "a/migrations/5_b.sql")
	if got := strings.Join(migrationLines(t.Context(), root, filepath.Join(root, "data")), "\n"); strings.Contains(got, "\x1b") || !strings.Contains(got, "duplicate: 5") {
		t.Errorf("%q", got)
	}
}

// A silent end would look like numbers in order.
func TestMigrationsSayWhatWasNotRead(t *testing.T) {
	root := t.TempDir()
	for i := range manyLines + 3 {
		place(t, root, fmt.Sprintf("m%02d/migrations/1_a.sql", i), fmt.Sprintf("m%02d/migrations/3_b.sql", i))
	}
	got := migrationLines(t.Context(), root, "")
	if len(got) != manyLines+1 || got[manyLines] != "migrations: 3 more lines are not shown" {
		t.Errorf("%d lines, the last is %q", len(got), got[len(got)-1])
	}
	if os.Getuid() > 0 { // root can read everything
		closed := t.TempDir()
		place(t, closed, "db/migrations/1_a.sql", "other/x")
		for _, folder := range []string{"db/migrations", "other"} {
			folder = filepath.Join(closed, folder)
			if err := os.Chmod(folder, 0); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(folder, 0o700)
		}
		if got := migrationLines(t.Context(), closed, ""); !slices.Equal(got, []string{"migrations: 1 migration folders could not be read"}) {
			t.Errorf("a closed folder: %q", got)
		}
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if got := migrationLines(ended, root, ""); len(got) != 1 || !strings.Contains(got[0], "not every folder was looked at") {
		t.Errorf("without time: %q", got)
	}
}
