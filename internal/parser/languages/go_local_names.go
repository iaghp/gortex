package languages

import (
	"bytes"

	sitter "github.com/zzet/gortex/internal/parser/tsitter"
)

// goLocalNames knows where the names one Go function declares are in scope:
// its receiver, parameters and named results, and the variables and types of
// its body and of the closures in it. The body is read at the first lookup of a
// name that the text of the function may declare.
type goLocalNames struct {
	decl       *sitter.Node
	src        []byte
	imports    map[string]string
	paramTypes map[string]goParamType // of the function itself, by name
	typeParams map[string]bool
	mayDeclare map[string]bool
	mayHide    map[string]bool
	mayBeParam map[string]bool
	scopes     map[string][]goNameScope
}

func newGoLocalNames(decl *sitter.Node, src []byte, imports map[string]string) *goLocalNames {
	l := &goLocalNames{decl: decl, src: src, imports: imports}
	for _, p := range goTypeParams(decl, src) {
		l.addTypeParam(p["name"])
	}
	if args := goReceiverTypeArgs(decl); args != nil {
		for arg := range args.NamedChildren() {
			l.addTypeParam(arg.Content(src))
		}
	}
	l.paramTypes = l.typesOfParams(decl)
	return l
}

func (l *goLocalNames) addTypeParam(name string) {
	if l.typeParams == nil {
		l.typeParams = map[string]bool{}
	}
	l.typeParams[name] = true
}

// goParamType says which package the type of a parameter is from: the import path,
// or, for a type written without a package, the name of the type.
type goParamType struct {
	importPath string
	ownType    string
}

// goNameScope is the byte range in which one declaration of a name applies. A
// parameter also has its type.
type goNameScope struct {
	from, end uint32
	param     goParamType
}

// declared reports whether name, used at byte pos, means something the function
// declares and not the package-level declaration of that name.
func (l *goLocalNames) declared(name string, pos uint32) bool {
	if l == nil || name == "" || !l.mayBeDeclared(name) {
		return false
	}
	l.read()
	for _, s := range l.scopes[name] {
		if s.from <= pos && pos < s.end {
			return true
		}
	}
	return false
}

// paramType returns the type of the parameter that name means at byte pos, in the
// function or in a closure of it. It is empty when name is no parameter there.
func (l *goLocalNames) paramType(name string, pos uint32) goParamType {
	if l == nil {
		return goParamType{}
	}
	own, isParam := l.paramTypes[name]
	if !isParam && !l.mayBeClosureParam(name) || !l.mayBeHidden(name) {
		return own
	}
	l.read()
	inner := goNameScope{}
	for _, s := range l.scopes[name] {
		if s.from <= pos && pos < s.end && s.from >= inner.from {
			inner = s
		}
	}
	return inner.param
}

// mayBeClosureParam reports whether the text of the body has name where a
// parameter of a closure could be.
func (l *goLocalNames) mayBeClosureParam(name string) bool {
	if may, known := l.mayBeParam[name]; known {
		return may
	}
	if l.mayBeParam == nil {
		l.mayBeParam = map[string]bool{}
	}
	may := false
	if body := l.decl.ChildByFieldName("body"); body != nil && name != "" {
		text := l.src[body.StartByte():body.EndByte()]
		at := bytes.Index(text, []byte("func("))
		for at >= 0 && !may {
			i := bytes.Index(text[at:], []byte(name))
			if i < 0 {
				break
			}
			before := bytes.TrimRight(text[:at+i], " \t\n")
			at += i + len(name)
			may = bytes.HasSuffix(before, []byte("func(")) || bytes.HasSuffix(before, []byte(","))
			if after := text[at:]; may && !bytes.HasPrefix(after, []byte(",")) {
				// Neither `f(a, t)` nor `a, err := f()` has a type after the name.
				may = bytes.HasPrefix(after, []byte(" ")) &&
					!bytes.HasPrefix(after, []byte(" =")) && !bytes.HasPrefix(after, []byte(" :="))
			}
		}
	}
	l.mayBeParam[name] = may
	return may
}

// mayBeHidden reports whether the text of the body has a parameter's name where a
// declaration could be. Most parameters are only used, as in `t.Stop()`, `f(t)`
// and `f(t, x)`, and then the scopes need not be read.
func (l *goLocalNames) mayBeHidden(name string) bool {
	if may, known := l.mayHide[name]; known {
		return may
	}
	if l.mayHide == nil {
		l.mayHide = map[string]bool{}
	}
	may := false
	if body := l.decl.ChildByFieldName("body"); body != nil {
		text := l.src[body.StartByte():body.EndByte()]
		for at := 0; !may; {
			i := bytes.Index(text[at:], []byte(name))
			if i < 0 {
				break
			}
			start := at + i
			at = start + len(name)
			if start == 0 || at == len(text) || text[start-1] == '.' || isGoIdentByte(text[start-1]) {
				continue
			}
			switch text[at] {
			case ' ', '\t', '\n', ':':
				may = true
			case ',':
				may = text[start-1] != '(' || bytes.HasSuffix(text[:start], []byte("func("))
			}
		}
	}
	l.mayHide[name] = may
	return may
}

// read fills the scopes.
func (l *goLocalNames) read() {
	if l.scopes == nil {
		l.scopes = map[string][]goNameScope{}
		l.decl.WithScratch(func() { l.function(l.decl) })
	}
}

// mayBeDeclared reports whether the text of the function has name without a
// parenthesis after it. Most builtins and package functions are only called, and
// gofmt puts a space after a declared name. Without gofmt, `var f(int)` is missed
// and a call of f keeps its link to the package function.
func (l *goLocalNames) mayBeDeclared(name string) bool {
	if may, known := l.mayDeclare[name]; known {
		return may
	}
	if l.mayDeclare == nil {
		l.mayDeclare = map[string]bool{}
	}
	may := false
	text := l.src[l.decl.StartByte():l.decl.EndByte()]
	for at := 0; !may; {
		i := bytes.Index(text[at:], []byte(name))
		if i < 0 {
			break
		}
		start := at + i
		at = start + len(name)
		partOfName := start > 0 && (text[start-1] == '.' || isGoIdentByte(text[start-1])) ||
			at < len(text) && isGoIdentByte(text[at])
		may = !partOfName && at < len(text) && text[at] != '('
	}
	l.mayDeclare[name] = may
	return may
}

func (l *goLocalNames) declare(name *sitter.Node, from, end uint32) {
	if name == nil {
		return
	}
	text := name.Content(l.src)
	l.scopes[text] = append(l.scopes[text], goNameScope{from: from, end: end})
}

// declareNames declares the identifiers directly in n, which is a declaration
// or the left side of one.
func (l *goLocalNames) declareNames(n *sitter.Node, from, end uint32) {
	if n == nil {
		return
	}
	for c := range n.NamedChildren() {
		if c.Type() == "identifier" {
			l.declare(c, from, end)
		}
	}
}

// function reads a declared function or a function literal.
func (l *goLocalNames) function(n *sitter.Node) {
	body := n.ChildByFieldName("body")
	if body == nil {
		return
	}
	for _, field := range []string{"receiver", "type_parameters", "parameters", "result"} {
		if list := n.ChildByFieldName(field); list != nil {
			for decl := range list.NamedChildren() {
				l.declareNames(decl, body.StartByte(), body.EndByte())
			}
		}
	}
	for name, typ := range l.typesOfParams(n) {
		scopes := l.scopes[name]
		scopes[len(scopes)-1].param = typ
	}
	l.walk(body, body.EndByte())
}

// walk reads n, whose declarations apply up to end unless n opens a scope of
// its own. A variable is in scope after its declaration, a type from its name on.
func (l *goLocalNames) walk(n *sitter.Node, end uint32) {
	switch n.Type() {
	case "func_literal":
		l.function(n)
		return
	case "block", "if_statement", "for_statement", "expression_switch_statement", "select_statement",
		"expression_case", "type_case", "default_case", "communication_case":
		end = n.EndByte()
	case "type_switch_statement":
		end = n.EndByte()
		if value := n.ChildByFieldName("value"); value != nil {
			l.declareNames(n.ChildByFieldName("alias"), value.EndByte(), end)
		}
	case "short_var_declaration":
		l.declareNames(n.ChildByFieldName("left"), n.EndByte(), end)
	case "range_clause", "receive_statement":
		left, right := n.ChildByFieldName("left"), n.ChildByFieldName("right")
		if left != nil && right != nil && bytes.Contains(l.src[left.EndByte():right.StartByte()], []byte(":=")) {
			l.declareNames(left, n.EndByte(), end)
		}
	case "var_spec":
		l.declareNames(n, n.EndByte(), end)
	case "type_spec", "type_alias":
		if name := n.ChildByFieldName("name"); name != nil {
			l.declare(name, name.StartByte(), end)
		}
	case "statement_list", "labeled_statement", "for_clause", "var_declaration", "var_spec_list", "type_declaration":
	default:
		// Any other node holds declarations only inside a function literal.
		if !bytes.Contains(l.src[n.StartByte():n.EndByte()], []byte("func")) {
			return
		}
	}
	for c := range n.NamedChildren() {
		l.walk(c, end)
	}
}

// typesOfParams returns the type of the receiver and of each parameter of a function
// that is from another package or written without one.
func (l *goLocalNames) typesOfParams(fn *sitter.Node) map[string]goParamType {
	var out map[string]goParamType
	for _, field := range []string{"receiver", "parameters"} {
		list := fn.ChildByFieldName(field)
		if list == nil {
			continue
		}
		for decl := range list.NamedChildren() {
			typeNode := decl.ChildByFieldName("type")
			if typeNode == nil {
				continue
			}
			typ := l.paramTypeOf(typeNode)
			if typ == (goParamType{}) {
				continue
			}
			for c := range decl.NamedChildren() {
				if c.Type() == "identifier" {
					if out == nil {
						out = map[string]goParamType{}
					}
					out[c.Content(l.src)] = typ
				}
			}
		}
	}
	return out
}

func (l *goLocalNames) paramTypeOf(typeNode *sitter.Node) goParamType {
	name := normalizeGoTypeName(typeNode.Content(l.src))
	path, qualified := goParamTypeImport(typeNode, l.src, name, l.imports)
	if qualified || name == "" || l.typeParams[name] || !goBareHierarchyType(typeNode, l.src, name) {
		return goParamType{importPath: path}
	}
	return goParamType{ownType: name}
}
