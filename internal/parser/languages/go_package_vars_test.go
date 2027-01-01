package languages

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zzet/gortex/internal/graph"
)

func TestGoPackageVariableConstructor(t *testing.T) {
	result, err := NewGoExtractor().Extract("a/a.go", []byte(`package a

import "example.com/log"

var one = log.Named("a")

var (
	two, three         = NewTwo(), log.New()
	typed      Logger  = log.Named("b")
	literal            = &conn{}
	method             = one.With("c")
)
`))
	require.NoError(t, err)
	got := map[string][2]any{}
	for _, n := range result.Nodes {
		if n.Kind == graph.KindVariable {
			got[n.Name] = [2]any{n.Meta[graph.MetaGoVarConstructor], n.Meta[graph.MetaGoVarConstructorImport]}
		}
	}
	assert.Equal(t, map[string][2]any{
		"one":     {"log.Named", "example.com/log"},
		"two":     {"NewTwo", nil},
		"three":   {"log.New", "example.com/log"},
		"typed":   {nil, nil},
		"literal": {nil, nil},
		"method":  {nil, nil},
	}, got)
}

func TestGoReceiverIsAPackageVariable(t *testing.T) {
	result, err := NewGoExtractor().Extract("a/a.go", []byte(`package a

import "example.com/log"

func (s *server) run(arg *server) {
	logger.Info()
	log.Info()
	arg.Info()
	s.Info()
	s.logger.Info()
	func() { logger.Info() }()
	if logger := arg.log(); logger != nil {
		logger.Info()
	}
	logger.Info()
}
`))
	require.NoError(t, err)
	var lines []int
	for _, e := range result.Edges {
		if e.Kind == graph.EdgeCalls && e.Meta[graph.MetaGoReceiverVar] != nil {
			assert.Equal(t, "logger", e.Meta[graph.MetaGoReceiverVar])
			lines = append(lines, e.Line)
		}
	}
	assert.Equal(t, []int{6, 11, 15}, lines)
}

func TestGoReturnedType(t *testing.T) {
	for name, c := range map[string]struct{ body, want string }{
		"literal":             {"func New() Logger { return &conn{} }", "conn"},
		"value and error":     {"func New() (Logger, error) { return conn{}, nil }", "conn"},
		"new":                 {"func New() Logger { return new(conn) }", "conn"},
		"local":               {"func New() Logger { c := &conn{}; c.x = 1; return c }", "conn"},
		"cached":              {"var cache = map[string]*conn{}\nfunc New(k string) Logger { if c, ok := cache[k]; ok { return c }; c := &conn{}; return c }", "conn"},
		"cache made":          {"var cache = make(map[string]*conn)\nfunc New(k string) Logger { c, ok := cache[k]; _ = ok; return c }", "conn"},
		"closure":             {"func New() Logger { f := func() int { return 1 }; f(); return &conn{} }", "conn"},
		"two types":           {"func New(b bool) Logger { if b { return &other{} }; return &conn{} }", ""},
		"two types one name":  {"func New(b bool) Logger { if c := (&other{}); b { return c }; c := &conn{}; return c }", ""},
		"parameter":           {"func New(c Logger) Logger { if c != nil { return c }; return &conn{} }", ""},
		"unknown call":        {"func New(b bool) Logger { if b { return dial() }; return &conn{} }", ""},
		"nil":                 {"func New(b bool) Logger { if b { return nil }; return &conn{} }", ""},
		"bare return":         {"func New() (l Logger) { l = &conn{}; return }", ""},
		"other package":       {"func New() Logger { return &log.Conn{} }", ""},
		"declared type":       {"func New() conn { return conn{} }", ""},
		"declared as pointer": {"func New() *conn { return &conn{} }", ""},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := NewGoExtractor().Extract("a/a.go", []byte("package a\n\n"+c.body+"\n"))
			require.NoError(t, err)
			for _, n := range result.Nodes {
				if n.Name == "New" && n.Kind == graph.KindFunction {
					got, _ := n.Meta[graph.MetaGoReturnedType].(string)
					assert.Equal(t, c.want, got)
				}
			}
		})
	}
}
