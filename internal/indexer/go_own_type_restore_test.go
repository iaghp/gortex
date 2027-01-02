package indexer

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/zzet/gortex/internal/graph"
)

// While the file of a type is gone, `t *Timer` is no Timer of another package. Its
// calls wait and are back with the file, also those through a dot import. A field use
// moves to another field of the name instead: one that waits loses its accesses_field row.
func TestGoOwnTypeLinksWaitForTheirFile(t *testing.T) {
	timers := map[string]string{
		"defs.go": `package shop

type Timer struct{ C chan int }

func (t *Timer) Reset(d int) {}
`,
		"dot/defs.go": `package dot

type Timer struct{ C chan int }

func (t *Timer) Reset(d int) {}
`,
	}
	files := map[string]string{
		"go.mod": "module example.com/shop\n\ngo 1.24\n",
		"pb/timer.go": `package pb

type Timer struct{ C int }

func (x *Timer) Reset(d int) {}
`,
		"internal/internal.go": `package internal

type Timer interface {
	Stop() bool
}
`,
		"own.go": `package shop

func own(t *Timer, d int) chan int {
	t.Reset(d)
	return t.C
}

func (t *Timer) again(d int) {
	t.Reset(d)
}
`,
		"use/use.go": `package use

import . "example.com/shop/dot"

func own(t *Timer, d int) chan int {
	t.Reset(d)
	return t.C
}
`,
	}
	for name, body := range timers {
		files[name] = body
	}
	links := func(g graph.Store) []string {
		var out []string
		for _, e := range g.AllEdges() {
			if e.FilePath != "own.go" && e.FilePath != "use/use.go" || strings.HasPrefix(e.To, "builtin::") || !slices.Contains([]graph.EdgeKind{
				graph.EdgeTypedAs, graph.EdgeCalls, graph.EdgeArgOf, graph.EdgeReads,
			}, e.Kind) {
				continue
			}
			from, _, _ := strings.Cut(e.From, "@")
			to, _, _ := strings.Cut(e.To, "@")
			out = append(out, string(e.Kind)+" "+from+" -> "+to)
		}
		slices.Sort(out)
		return out
	}
	want := []string{
		"arg_of own.go::Timer.again#param:d -> defs.go::Timer.Reset#param:d",
		"arg_of own.go::own#param:d -> defs.go::Timer.Reset#param:d",
		"arg_of use/use.go::own#param:d -> dot/defs.go::Timer.Reset#param:d",
		"calls own.go::Timer.again -> defs.go::Timer.Reset",
		"calls own.go::own -> defs.go::Timer.Reset",
		"calls use/use.go::own -> dot/defs.go::Timer.Reset",
		"reads own.go::own -> defs.go::Timer.C",
		"reads use/use.go::own -> dot/defs.go::Timer.C",
		"typed_as own.go::own#param:t -> defs.go::Timer",
		"typed_as use/use.go::own#param:t -> dot/defs.go::Timer",
	}

	for _, backend := range []string{"memory", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range files {
				path := filepath.Join(dir, name)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				writeFile(t, path, body)
			}
			idx := newTestIndexer(graph.New())
			if backend == "sqlite" {
				idx, _ = newSQLiteIndexer(t)
			}
			_, err := idx.Index(dir)
			require.NoError(t, err)
			require.Equal(t, want, links(idx.Graph()), "after the index")

			for name, body := range timers {
				path := filepath.Join(dir, name)
				require.NoError(t, os.Remove(path))
				_, err = idx.IncrementalReindexPaths(dir, []string{path})
				require.NoError(t, err)
				for _, link := range links(idx.Graph()) {
					from, to, _ := strings.Cut(link, " -> ")
					if !strings.HasPrefix(from, "reads ") && strings.Contains(from, "use/") == strings.HasPrefix(name, "dot/") {
						require.Contains(t, to, "unresolved::", "%s without %s", from, name)
					}
				}
				writeFile(t, path, body)
				_, err = idx.IncrementalReindexPaths(dir, []string{path})
				require.NoError(t, err)
				require.Equal(t, want, links(idx.Graph()), "with %s back", name)
			}
		})
	}
}
