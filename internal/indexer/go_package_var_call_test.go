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

// A call on a package variable goes to the type that the function behind the
// variable returns, whatever else has a method of that name.
func TestGoCallsOnAPackageVariable(t *testing.T) {
	files := map[string]string{
		"go.mod": "module example.com/rpc\n\ngo 1.24\n",
		"grpclog/component.go": `package grpclog

type Logger interface{ V(l int) bool }

type componentData struct{ name string }

var cache = map[string]*componentData{}

func (c *componentData) Fatalf(format string, args ...any) {}

func Component(name string) Logger {
	if c, ok := cache[name]; ok {
		return c
	}
	c := &componentData{name}
	cache[name] = c
	return c
}
`,
		"grpctest/tlogger.go": `package grpctest

type tLogger struct{}

func New() *tLogger { return nil }

func (g *tLogger) Fatalf(format string, args ...any) {}
`,
		"balancer/logging.go": `package balancer

import (
	"log"

	"example.com/rpc/grpclog"
)

var (
	logger = grpclog.Component("balancer")
	std    = log.Default()
)
`,
		"balancer/balancer.go": `package balancer

func update(err error) {
	logger.Fatalf("update: %v", err)
}

func viaStd(err error) {
	std.Fatalf("update: %v", err)
}

func hidden(err error, other func() interface{ Fatalf(string, ...any) }) {
	logger := other()
	logger.Fatalf("hidden: %v", err)
}
`,
		"balancer/balancer_ext_test.go": `package balancer_test

import (
	"testing"

	"example.com/rpc/grpctest"
)

var logger = grpctest.New()

func TestUpdate(t *testing.T) { t.Fatalf("update: %v", 1) }

func TestLogger(*testing.T) { logger.Fatalf("update: %v", 1) }
`,
	}
	links := func(g graph.Store) []string {
		var out []string
		for _, e := range g.AllEdges() {
			if e.Kind == graph.EdgeCalls && strings.HasSuffix(e.To, "Fatalf") {
				out = append(out, strings.TrimPrefix(e.From, "balancer/")+" -> "+e.To)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	want := []string{
		"balancer.go::hidden -> unresolved::*.Fatalf",
		"balancer.go::update -> grpclog/component.go::componentData.Fatalf",
		"balancer.go::viaStd -> unresolved::*.Fatalf",
		"balancer_ext_test.go::TestLogger -> grpctest/tlogger.go::tLogger.Fatalf",
		"balancer_ext_test.go::TestUpdate -> unresolved::*.Fatalf",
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

			reindex := func(name string) {
				_, err := idx.IncrementalReindexPaths(dir, []string{filepath.Join(dir, name)})
				require.NoError(t, err)
			}
			for _, name := range []string{"balancer/balancer.go", "balancer/logging.go", "grpclog/component.go", "grpctest/tlogger.go"} {
				bumpMtime(t, filepath.Join(dir, name), files[name]+"\n// saved\n")
				reindex(name)
				require.Equal(t, want, links(idx.Graph()), "after saving "+name)
			}
			for _, name := range []string{"grpctest/tlogger.go", "grpclog/component.go", "balancer/logging.go"} {
				require.NoError(t, os.Remove(filepath.Join(dir, name)))
				reindex(name)
				if name == "grpctest/tlogger.go" {
					require.Contains(t, links(idx.Graph()), want[1], "without "+name)
					require.Contains(t, links(idx.Graph()), want[4], "without "+name)
				}
				writeFile(t, filepath.Join(dir, name), files[name])
				reindex(name)
				require.Equal(t, want, links(idx.Graph()), "after restoring "+name)
			}
		})
	}
}
