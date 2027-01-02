package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/zzet/gortex/internal/config"
	"github.com/zzet/gortex/internal/graph"
	"github.com/zzet/gortex/internal/graph/store_sqlite"
	"github.com/zzet/gortex/internal/indexer"
	"github.com/zzet/gortex/internal/parser"
	"github.com/zzet/gortex/internal/parser/languages"
)

// The links of `t *Timer` wait for the file of Timer across restarts, whether the
// daemon runs while the file goes and comes back or not.
func TestGoOwnTypeLinksSurviveRestarts(t *testing.T) {
	dir := t.TempDir()
	repo, defs := filepath.Join(dir, "shop"), filepath.Join(dir, "shop", "defs.go")
	files := map[string]string{
		"go.mod":      "module example.com/shop\n\ngo 1.24\n",
		"defs.go":     "package shop\n\ntype Timer struct{ C chan int }\n\nfunc (t *Timer) Reset(d int) {}\n",
		"own.go":      "package shop\n\nfunc own(t *Timer, d int) chan int {\n\tt.Reset(d)\n\treturn t.C\n}\n",
		"pb/timer.go": "package pb\n\ntype Timer struct{ C int }\n\nfunc (x *Timer) Reset(d int) {}\n",
	}
	for name, body := range files {
		path := filepath.Join(repo, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	cfg := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfg, fmt.Appendf(nil, "repos:\n  - {path: %s, name: shop}\n", repo), 0o600))

	// start runs a daemon's startup, then the change, and returns the links of own.
	start := func(change func(*indexer.MultiIndexer)) (links []string) {
		store, err := store_sqlite.Open(filepath.Join(dir, "store.db"))
		require.NoError(t, err)
		defer store.Close()
		cm, err := config.NewConfigManager(cfg)
		require.NoError(t, err)
		reg := parser.NewRegistry()
		languages.RegisterAll(reg)
		logger := zap.NewNop()
		idx := indexer.New(store, reg, config.Default().Index, logger)
		mi := indexer.NewMultiIndexer(store, reg, idx.Search(), cm, logger)
		watcher, _ := warmupDaemonState(&daemonState{graph: store, indexer: idx, multiIndexer: mi, configManager: cm}, logger, func() {})
		if watcher != nil {
			defer func() { _ = watcher.Stop() }()
		}
		if change != nil {
			change(mi)
		}
		for _, e := range store.AllEdges() {
			if strings.HasPrefix(e.From, "shop/own.go::own") && strings.Contains(e.To, "Timer") && e.Kind != graph.EdgeAccessesField {
				links = append(links, fmt.Sprintf("%s -%s-> %s", e.From, e.Kind, e.To))
			}
		}
		sort.Strings(links)
		return links
	}
	save := func(mi *indexer.MultiIndexer) {
		_, err := mi.IncrementalReindexRepo("shop", []string{defs})
		require.NoError(t, err)
	}
	remove := func() { require.NoError(t, os.Remove(defs)) }
	restore := func() { require.NoError(t, os.WriteFile(defs, []byte(files["defs.go"]), 0o600)) }

	fresh := start(nil)
	require.Len(t, fresh, 4)
	for _, link := range fresh {
		require.Contains(t, link, "shop/defs.go::Timer")
	}

	remove()
	gone := start(nil)
	for _, link := range gone {
		require.True(t, strings.Contains(link, "-reads->") || !strings.Contains(link, "pb/timer.go"), "%s, removed while stopped", link)
	}
	restore()
	require.Equal(t, fresh, start(nil), "restored while stopped")

	start(func(mi *indexer.MultiIndexer) { remove(); save(mi) })
	require.Equal(t, gone, start(nil), "removed while running")
	require.Equal(t, fresh, start(func(mi *indexer.MultiIndexer) { restore(); save(mi) }), "restored while running")
	require.Equal(t, fresh, start(nil), "after the last restart")
}
