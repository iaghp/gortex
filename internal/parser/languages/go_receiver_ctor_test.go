package languages

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/zzet/gortex/internal/graph"
)

func TestGoExtractor_ReceiverConstructor(t *testing.T) {
	tests := []struct {
		name, body string
		want       any
		wantImport any
	}{
		{"function of the package", "x := NewStore(); x.Load()", "NewStore", nil},
		{"function of an imported package", "x := lib.NewStore(); x.Load()", "lib.NewStore", "example.com/shop/lib"},
		{"first of two results", "x, err := NewStore(); x.Load(); _ = err", "NewStore", nil},
		{"second of two results", "var x Store; s, x := NewStore(); x.Load(); _ = s", nil, nil},
		{"first of two constructors", "x, y := NewStore(), NewIndex(); x.Load(); _ = y", "NewStore", nil},
		{"second of two constructors", "y, x := NewIndex(), NewStore(); x.Load(); _ = y", "NewStore", nil},
		{"method called like a constructor", "x := factory.NewStore(); x.Load()", nil, nil},
		{"composite literal", "x := &Store{}; x.Load()", nil, nil},
		{"declared type", "x := NewStore(); { var x Store; x.Load() }", nil, nil},
		{"another function's variable", "var x Store; x.Load()\n}\n\nfunc other() {\nx := lib.NewStore(); _ = x", "lib.NewStore", nil},
		{"declared again below", "x := lib.NewStore(); x.Load()\n{ var x Store; _ = x }", "lib.NewStore", "example.com/shop/lib"},
		{"assigned from something else above", "x := lib.NewStore(); _ = x\n{ x := load()\nx.Load() }", "lib.NewStore", nil},
		{"parameter", "param.Load(); func() { param := NewStore(); _ = param }()", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := "package p\n\nimport \"example.com/shop/lib\"\n\nfunc run(factory *Factory, param *Store) {\n" + tt.body + "\n}\n"
			result, err := NewGoExtractor().Extract("p/file.go", []byte(src))
			require.NoError(t, err)
			var call *graph.Edge
			for _, e := range result.Edges {
				if e.Kind == graph.EdgeCalls && e.To == "unresolved::*.Load" {
					call = e
				}
			}
			require.NotNil(t, call)
			assert.Equal(t, "Store", call.Meta["receiver_type"])
			assert.Equal(t, tt.want, call.Meta["receiver_ctor"])
			assert.Equal(t, tt.wantImport, call.Meta["receiver_ctor_import"])
		})
	}
}

// The package of a parameter's type is its import path, or for a type written
// without one the name of the type.
func TestGoExtractor_ReceiverParameterPackage(t *testing.T) {
	tests := []struct {
		name, body string
		want       any
	}{
		{"parameter", "t.Stop()", "time"},
		{"in a closure", "func() { t.Stop() }()", "time"},
		{"of an imported package", "o.Stop()", "example.com/shop/pb"},
		{"of this package", "own.Stop()", "Timer"},
		{"hidden by a loop variable", "for _, t := range all { t.Stop() }", nil},
		{"hidden by a closure's parameter", "func(t *Timer) { t.Stop() }(own)", "Timer"},
		{"of a closure's parameter", "func(own *time.Timer) { own.Stop() }(t)", "time"},
		{"of the innermost parameter", "func(t *pb.Timer) { t.Stop() }(o)", "example.com/shop/pb"},
		{"of the first of a closure's parameters", "func(own, u *time.Timer) { own.Stop() }(t, t)", "time"},
		{"of a closure's later parameter", "func(\n\tn int,\n\town *time.Timer,\n) { own.Stop() }(1, t)", "time"},
		{"after the closure", "func(own *time.Timer) {}(t)\nown.Stop()", "Timer"},
		{"of a variable that hides a closure's parameter", "func(own *time.Timer) { own := all[0]; own.Stop() }(t)", nil},
		{"hidden by the first of a closure's parameters", "func(t, u *Timer) { t.Stop() }(own, own)", "Timer"},
		{"hidden without gofmt", "if t:=own; t != nil { t.Stop() }", nil},
		{"passed on before", "use(t, own); t.Stop()", "time"},
		{"after a loop that hid it", "for _, t := range all { _ = t }\nt.Stop()", "time"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := "package p\n\nimport (\n\t\"time\"\n\n\t\"example.com/shop/pb\"\n)\n\nfunc run(t *time.Timer, o *pb.Timer, own *Timer, all []*Timer) {\n" + tt.body + "\n}\n"
			result, err := NewGoExtractor().Extract("p/file.go", []byte(src))
			require.NoError(t, err)
			var call *graph.Edge
			for _, e := range result.Edges {
				if e.Kind == graph.EdgeCalls && e.To == "unresolved::*.Stop" {
					call = e
				}
			}
			require.NotNil(t, call)
			assert.Equal(t, "Timer", call.Meta["receiver_type"])
			got := call.Meta["receiver_import"]
			if got == nil {
				got = call.Meta[graph.MetaGoOwnType]
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGoExtractor_OwnTypeOfReceiver(t *testing.T) {
	src := `package p

func (b *Box[T]) put(t T)          { b.Drop(); t.Stop() }
func run[U Stopper](u U, all []Box) { u.Halt(); all.Pop() }
func sum(m map[string]Box)          { m.Len() }
`
	result, err := NewGoExtractor().Extract("p/file.go", []byte(src))
	require.NoError(t, err)
	got := map[string]any{}
	for _, e := range result.Edges {
		if e.Kind == graph.EdgeCalls {
			got[strings.TrimPrefix(e.To, "unresolved::*.")] = e.Meta[graph.MetaGoOwnType]
		}
	}
	assert.Equal(t, map[string]any{"Drop": "Box", "Stop": nil, "Halt": nil, "Pop": "Box", "Len": nil}, got)
}
