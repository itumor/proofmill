package plan

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
)

// graphFile lies beside repos/ in the folder of the planner's run, and goes away with it.
const graphFile = "graph.json"

// maxGoFile is far more than any file that a person wrote.
const maxGoFile = 8 << 20

const graphNote = "This graph may be incomplete. It holds only the imports of Go files. Calls by reflection, generated code and " +
	"configuration are not in it, and neither are other languages and the folders that Go leaves out (vendor, testdata, " +
	"names that begin with a dot or an underscore). An edge whose `to` is no node leads to a package outside these " +
	"repositories, or to one without a readable Go file. A node of the kind `unknown` is a file that could not be read."

type graph struct {
	Note  string `json:"note"`
	Nodes []node `json:"nodes"`
	Edges []edge `json:"edges"`
}

// node is a Go package, or a file that nobody could read. A folder is one package, with its tests.
type node struct {
	ID     string `json:"id"`   // repo:path
	Kind   string `json:"kind"` // package or unknown
	Repo   string `json:"repo"`
	Path   string `json:"path"`             // the folder of a package, or the file
	Import string `json:"import,omitempty"` // how other packages name it; empty without a go.mod
	Error  string `json:"error,omitempty"`
}

type edge struct {
	From      string `json:"from"`
	To        string `json:"to"` // the ID of a node, or the import path of a package outside the repos
	Import    string `json:"import"`
	CrossRepo bool   `json:"cross_repo"`
	TestOnly  bool   `json:"test_only,omitempty"`
}

// module is a folder with a go.mod. Its path is empty when the file does not say one.
type module struct{ repo, dir, path string }

// writeGraph reads the clones in dir/repos and writes the graph into dir. What it cannot read
// becomes an unknown node, because the graph only informs and must not stop a plan.
func writeGraph(ctx context.Context, dir string, repos []string) error {
	g, err := graphOf(ctx, filepath.Join(dir, "repos"), repos)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(g, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, graphFile), append(b, '\n'), 0o600)
}

// use is one import of a package. The value in reader.uses says whether only tests need it.
type use struct{ repo, dir, path string }

type reader struct {
	nodes   map[string]node
	uses    map[use]bool
	modules []module
}

// graphOf fails only when ctx ends.
func graphOf(ctx context.Context, clones string, repos []string) (graph, error) {
	r := reader{nodes: map[string]node{}, uses: map[use]bool{}}
	for _, repo := range repos {
		if err := r.repo(ctx, filepath.Join(clones, repo), repo); ctx.Err() != nil {
			return graph{}, ctx.Err()
		} else if err != nil {
			r.unknown(repo, ".", err)
		}
	}
	for id, n := range r.nodes {
		if n.Kind == "package" {
			n.Import = r.importPath(n)
			r.nodes[id] = n
		}
	}
	g := graph{Note: graphNote, Nodes: []node{}, Edges: []edge{}}
	for _, n := range r.nodes {
		g.Nodes = append(g.Nodes, n)
	}
	for u, test := range r.uses {
		e := edge{From: id(u.repo, u.dir), To: u.path, Import: u.path, TestOnly: test}
		if m, ok := r.find(u); ok {
			e.To, e.CrossRepo = id(m.repo, m.dir), m.repo != u.repo
		}
		g.Edges = append(g.Edges, e)
	}
	slices.SortFunc(g.Nodes, func(a, b node) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(g.Edges, func(a, b edge) int { return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.Import, b.Import)) })
	return g, nil
}

func id(repo, p string) string { return repo + ":" + p }

func (r *reader) unknown(repo, p string, err error) {
	r.nodes[id(repo, p)] = node{ID: id(repo, p), Kind: "unknown", Repo: repo, Path: p, Error: err.Error()}
}

// repo reads the go.mod and .go files of one clone. No symbolic link of the repo leads out of it:
// links are left out, and the root refuses a path that leaves it.
func (r *reader) repo(ctx context.Context, clone, repo string) error {
	root, err := os.OpenRoot(clone)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			r.unknown(repo, name, err)
			return nil
		}
		base := path.Base(name)
		if name != "." && (base[0] == '.' || base[0] == '_' || d.IsDir() && (base == "vendor" || base == "testdata")) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || base != "go.mod" && path.Ext(base) != ".go" {
			return nil
		}
		b, err := content(root, name)
		if base == "go.mod" {
			m := module{repo: repo, dir: path.Dir(name), path: modfile.ModulePath(b)}
			if err == nil && m.path == "" {
				err = errors.New("no module path")
			}
			r.modules = append(r.modules, m)
		} else if err == nil {
			err = r.file(repo, name, b)
		}
		if err != nil {
			r.unknown(repo, name, err)
		}
		return nil
	})
}

func content(root *os.Root, name string) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxGoFile+1))
	if err == nil && len(b) > maxGoFile {
		return nil, fmt.Errorf("larger than %d bytes", maxGoFile)
	}
	return b, err
}

func (r *reader) file(repo, name string, b []byte) error {
	f, err := parser.ParseFile(token.NewFileSet(), name, bytes.NewReader(b), parser.ImportsOnly)
	if err != nil {
		return err
	}
	dir := path.Dir(name)
	r.nodes[id(repo, dir)] = node{ID: id(repo, dir), Kind: "package", Repo: repo, Path: dir}
	test := strings.HasSuffix(name, "_test.go")
	for _, i := range f.Imports {
		p, err := strconv.Unquote(i.Path.Value)
		if err != nil {
			return err
		}
		u := use{repo, dir, p}
		before, seen := r.uses[u]
		r.uses[u] = test && (before || !seen)
	}
	return nil
}

// below returns the rest of p after the folder or module base, and whether p lies in it.
func below(p, base string) (rest string, ok bool) {
	if p == base || base == "." {
		return strings.TrimPrefix(p, base), true
	}
	return strings.CutPrefix(p, base+"/")
}

// home is the module of a folder: the nearest go.mod above it.
func (r *reader) home(repo, dir string) (best module, rest string, ok bool) {
	for _, m := range r.modules {
		if m.repo != repo {
			continue
		}
		if s, in := below(dir, m.dir); in && (!ok || len(m.dir) > len(best.dir) || best.dir == ".") {
			best, rest, ok = m, s, true
		}
	}
	return best, rest, ok
}

func (r *reader) importPath(n node) string {
	m, rest, ok := r.home(n.Repo, n.Path)
	if !ok || m.path == "" {
		return ""
	}
	return path.Join(m.path, rest)
}

// place is a package folder that an import may mean.
type place struct{ repo, dir string }

// find says which folder of which repo an import means. Like Go it takes the longest module path
// that has the package. The importer's own module and repo win when two modules have the same path.
func (r *reader) find(u use) (found place, ok bool) {
	own, _, _ := r.home(u.repo, u.dir)
	best := -1
	for _, m := range r.modules {
		rest, in := below(u.path, m.path)
		if m.path == "" || !in {
			continue
		}
		p := place{m.repo, path.Join(m.dir, rest)}
		score := 4 * len(m.path)
		if _, there := r.nodes[id(p.repo, p.dir)]; there {
			score += 1 << 30
		}
		if m == own {
			score += 2
		} else if m.repo == u.repo {
			score++
		}
		if score > best {
			best, found, ok = score, p, true
		}
	}
	return found, ok
}
