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

// `t *time.Timer` is no Timer of the project, and `t *pb.Timer` is. A callback's
// own `t *testing.T` has no method of the project either, so no test link.
func TestGoStdlibParameterIsNotTheProjectsType(t *testing.T) {
	files := map[string]string{
		"go.mod": "module example.com/shop\n\ngo 1.24\n",
		"pb/timer.go": `package pb

type Timer struct{ C int }

func (x *Timer) Reset(d int) {}
`,
		"retry/std.go": `package retry

import "time"

func std(t *time.Timer, d time.Duration) any {
	t.Reset(d)
	return t.C
}
`,
		"retry/own.go": `package retry

import "example.com/shop/pb"

func own(t *pb.Timer, d int) any {
	t.Reset(d)
	return t.C
}
`,
		"pb/log.go": `package pb

type logger struct{}

func (l *logger) Fatalf(format string) {}
`,
		"retry/std_test.go": `package retry

import "testing"

func TestStd(t *testing.T) {
	t.Run("callback", func(t *testing.T) {
		t.Fatalf("a")
	})
	_ = func(b *testing.B) { b.Fatalf("b") }
}
`,
	}
	links := func(g graph.Store) []string {
		var out []string
		for _, e := range g.AllEdges() {
			if !strings.HasPrefix(e.FilePath, "retry/") || !slices.Contains([]graph.EdgeKind{
				graph.EdgeTypedAs, graph.EdgeCalls, graph.EdgeTests, graph.EdgeArgOf, graph.EdgeReads,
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
		"arg_of retry/own.go::own#param:d -> pb/timer.go::Timer.Reset#param:d",
		"arg_of retry/std.go::std#param:d -> unresolved::*.Reset",
		"calls retry/own.go::own -> pb/timer.go::Timer.Reset",
		"calls retry/std.go::std -> unresolved::*.Reset",
		"calls retry/std_test.go::TestStd -> unresolved::*.Fatalf",
		"calls retry/std_test.go::TestStd -> unresolved::*.Fatalf",
		"calls retry/std_test.go::TestStd -> unresolved::*.Run",
		"reads retry/own.go::own -> pb/timer.go::Timer.C",
		"reads retry/std.go::std -> unresolved::*.C",
		"typed_as retry/own.go::own#param:d -> builtin::go::type::int",
		"typed_as retry/own.go::own#param:t -> pb/timer.go::Timer",
		"typed_as retry/std.go::std#param:d -> unresolved::Duration",
		"typed_as retry/std.go::std#param:t -> unresolved::Timer",
		"typed_as retry/std_test.go::TestStd#param:t -> unresolved::T",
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

			for _, name := range []string{"retry/std.go", "pb/timer.go"} {
				path := filepath.Join(dir, name)
				bumpMtime(t, path, files[name]+"\n// saved\n")
				_, err := idx.IncrementalReindexPaths(dir, []string{path})
				require.NoError(t, err)
				require.Equal(t, want, links(idx.Graph()), "after saving "+name)
			}

			// The type keeps its name and only its package changes.
			path := filepath.Join(dir, "retry/own.go")
			for _, pkg := range []string{"time", "pb", "time", "pb"} {
				body := files["retry/own.go"]
				if pkg == "time" {
					body = strings.NewReplacer("example.com/shop/pb", "time", "pb.Timer", "time.Timer").Replace(body)
				}
				bumpMtime(t, path, body)
				_, err := idx.IncrementalReindexPaths(dir, []string{path})
				require.NoError(t, err)
				if got := links(idx.Graph()); pkg == "pb" {
					require.Equal(t, want, got, "after changing the type back")
				} else {
					require.NotContains(t, strings.Join(got, "\n"), "pb/timer.go", "after changing the type to time.Timer")
				}
			}
		})
	}
}

// TestGoParameterTypeMovesWithTypeCheck does the same after a type check, which
// links the methods of the standard library too. Other saves keep those links.
func TestGoParameterTypeMovesWithTypeCheck(t *testing.T) {
	const own = `package retry

import "example.com/shop/pb"

func own(t *pb.Timer, d int) { t.Reset(d) }
`
	std := strings.NewReplacer("example.com/shop/pb", "time", "pb.Timer", "time.Timer", "d int", "d time.Duration").Replace(own)
	t.Setenv("GORTEX_ENRICH_MIN_NODES", "0")
	builderIsolateGit(t)
	repo := builderTempDir(t, "parameter-type-moves")
	builderGit(t, repo, "init", "--initial-branch=main")
	builderWriteTree(t, repo, map[string]string{
		"go.mod":       "module example.com/shop\n\ngo 1.24\n",
		"pb/timer.go":  "package pb\n\ntype Timer struct{}\n\nfunc (x *Timer) Reset(d int) {}\n",
		"retry/own.go": std,
	})
	store := builderOpenStore(t, "parameter-type-moves")
	idx := newGoDeletionTestIndexer(t, store)
	call := func() string {
		for _, e := range store.AllEdges() {
			if e.Kind == graph.EdgeCalls && strings.HasSuffix(e.From, "retry/own.go::own") {
				return e.To
			}
		}
		return ""
	}
	_, err := idx.Index(repo)
	require.NoError(t, err)
	require.Equal(t, "ext::go:time::Timer.Reset", call())

	bare := "package retry\n\ntype Timer struct{}\n\nfunc (x *Timer) Reset(d int) {}\n\nfunc own(t *Timer, d int) { t.Reset(d) }\n"
	for _, save := range []struct{ body, want string }{
		{std + "\n// A line more.\n", "ext::go:time::Timer.Reset"},
		{bare, "retry/own.go::Timer.Reset"},
		{std, "unresolved::*.Reset"},
		{own, "pb/timer.go::Timer.Reset"},
		{std, "unresolved::*.Reset"},
	} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, "retry/own.go"), []byte(save.body), 0o644))
		_, err = idx.IncrementalReindexPaths(repo, []string{"retry/own.go"})
		require.NoError(t, err)
		_, got, _ := strings.Cut("/"+call(), "/")
		require.True(t, strings.HasSuffix(got, save.want), "%s", got)
	}
}
