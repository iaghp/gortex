package languages

import (
	sitter "github.com/zzet/gortex/internal/parser/tsitter"

	"github.com/zzet/gortex/internal/graph"
)

// stampGoVarConstructor records on a package variable the function whose result
// it holds: `var logger = grpclog.Component("core")`. With a declared type the
// function decides nothing.
func stampGoVarConstructor(n *graph.Node, name *sitter.Node, src []byte, imports map[string]string) {
	spec := name.Parent()
	if spec == nil || spec.Type() != "var_spec" || spec.ChildByFieldName("type") != nil {
		return
	}
	values := spec.ChildByFieldName("value")
	if values == nil {
		return
	}
	value := values.NamedChild(namedPosition(name))
	if value == nil {
		return
	}
	ctor, importPath := goConstructorName(value, src, imports)
	if ctor == "" {
		return
	}
	n.Meta[graph.MetaGoVarConstructor] = ctor
	if importPath != "" {
		n.Meta[graph.MetaGoVarConstructorImport] = importPath
	}
}

// goReturnedOtherType returns what goReturnedType does for a function whose first
// declared result can hide it: an interface is written as a name, not as a pointer.
func goReturnedOtherType(fn, result *sitter.Node, src []byte) string {
	if result != nil && result.Type() == "parameter_list" {
		if result = result.NamedChild(0); result != nil {
			result = result.ChildByFieldName("type")
		}
	}
	if result == nil || result.Type() != "type_identifier" && result.Type() != "qualified_type" {
		return ""
	}
	declared := result.Content(src)
	if isGoBuiltinOrKeyword(declared) {
		return ""
	}
	if returned := goReturnedType(fn, src); returned != declared {
		return returned
	}
	return ""
}

// goReturnedType returns the type of the package that every return statement of
// fn gives as its first result, or "" if that is not clear from this file. It says
// what is behind a result declared as an interface.
func goReturnedType(fn *sitter.Node, src []byte) string {
	body := goFuncBody(fn)
	if body == nil {
		return ""
	}
	returned := ""
	known := eachGoNode(body, func(n *sitter.Node) bool {
		if n.Type() != "return_statement" {
			return true
		}
		values := n.NamedChild(0)
		if values == nil || values.NamedChildCount() == 0 {
			return false
		}
		value := values.NamedChild(0)
		typ := goLiteralType(value, src)
		if value.Type() == "identifier" {
			typ = goLocalType(fn, value.Content(src), src)
		}
		if typ == "" || returned != "" && typ != returned {
			return false
		}
		returned = typ
		return true
	})
	if !known {
		return ""
	}
	return returned
}

// eachGoNode visits the nodes of a function body outside its closures, until
// visit returns false.
func eachGoNode(n *sitter.Node, visit func(*sitter.Node) bool) bool {
	for c := range n.NamedChildren() {
		if c.Type() != "func_literal" && (!visit(c) || !eachGoNode(c, visit)) {
			return false
		}
	}
	return true
}

// goLiteralType returns T for `T{}`, `&T{}` and `new(T)`, where T has no package
// in front of it.
func goLiteralType(n *sitter.Node, src []byte) string {
	if n.Type() == "unary_expression" {
		if n = n.ChildByFieldName("operand"); n == nil {
			return ""
		}
	}
	var typ *sitter.Node
	switch n.Type() {
	case "composite_literal":
		typ = n.ChildByFieldName("type")
	case "call_expression":
		if f, args := n.ChildByFieldName("function"), n.ChildByFieldName("arguments"); f != nil && args != nil && f.Content(src) == "new" {
			typ = args.NamedChild(0)
		}
	}
	return goOwnTypeName(typ, src)
}

func goOwnTypeName(typ *sitter.Node, src []byte) string {
	if typ != nil && typ.Type() == "pointer_type" {
		typ = typ.NamedChild(0)
	}
	if typ == nil || typ.Type() != "type_identifier" && typ.Type() != "identifier" {
		return ""
	}
	return typ.Content(src)
}

// goLocalType returns the type of the local variable name. All declarations of
// that name in fn have to agree.
func goLocalType(fn *sitter.Node, name string, src []byte) string {
	local := ""
	known := eachGoNode(fn, func(n *sitter.Node) bool {
		if n.Type() != "identifier" || n.Content(src) != name {
			return true
		}
		decl, names := n.Parent(), (*sitter.Node)(nil)
		if decl.Type() == "expression_list" {
			names, decl = decl, decl.Parent()
		}
		typ := ""
		switch decl.Type() {
		case "short_var_declaration":
			if left := decl.ChildByFieldName("left"); names == nil || left == nil || left.StartByte() != names.StartByte() {
				return true // a use on the right side
			}
			typ = goAssignedType(decl.ChildByFieldName("right"), namedPosition(n), src)
		case "parameter_declaration", "variadic_parameter_declaration", "var_spec", "const_spec", "range_clause",
			"receive_statement", "type_switch_statement":
			return false
		default:
			return true
		}
		if typ == "" || local != "" && typ != local {
			return false
		}
		local = typ
		return true
	})
	if !known {
		return ""
	}
	return local
}

// goAssignedType returns the type of the value at a position of the right side of
// an assignment. `v, ok := m[k]` gives v what the map of this package holds.
func goAssignedType(values *sitter.Node, position int, src []byte) string {
	if values == nil {
		return ""
	}
	value := values.NamedChild(position)
	if value == nil {
		return ""
	}
	if value.Type() != "index_expression" {
		return goLiteralType(value, src)
	}
	operand := value.ChildByFieldName("operand")
	if operand == nil || operand.Type() != "identifier" {
		return ""
	}
	return goPackageMapElement(value, operand.Content(src), src)
}

// goPackageMapElement returns the element type of the map that the file of n
// declares as the package variable name.
func goPackageMapElement(n *sitter.Node, name string, src []byte) string {
	for n.Parent() != nil {
		n = n.Parent()
	}
	for decl := range n.NamedChildren() {
		if decl.Type() != "var_declaration" {
			continue
		}
		element := ""
		eachGoNode(decl, func(spec *sitter.Node) bool {
			if spec.Type() != "var_spec" {
				return true
			}
			declared := spec.ChildByFieldName("name")
			if declared == nil || declared.Content(src) != name {
				return true
			}
			typ := spec.ChildByFieldName("type")
			if values := spec.ChildByFieldName("value"); typ == nil && values != nil {
				switch value := values.NamedChild(0); value.Type() {
				case "composite_literal":
					typ = value.ChildByFieldName("type")
				case "call_expression":
					if args := value.ChildByFieldName("arguments"); args != nil && args.NamedChildCount() > 0 {
						typ = args.NamedChild(0)
					}
				}
			}
			if typ != nil && typ.Type() == "map_type" {
				element = goOwnTypeName(typ.ChildByFieldName("value"), src)
			}
			return false
		})
		if element != "" {
			return element
		}
	}
	return ""
}
