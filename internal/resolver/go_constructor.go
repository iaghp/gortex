package resolver

import (
	"slices"
	"strings"

	"github.com/zzet/gortex/internal/graph"
)

// goConstructedType returns the type that the constructor behind a Go call's
// receiver returns. The extractor can only guess it from the name, and
// `NewCrossRepo()` may return a *CrossRepoResolver. It returns "" when the
// constructor isn't in the repository, or when several that match disagree.
func (r *Resolver) goConstructedType(e *graph.Edge) string {
	ctor, _ := e.Meta["receiver_ctor"].(string)
	if ctor == "" {
		return ""
	}
	name := ctor[strings.LastIndex(ctor, ".")+1:]
	callerDir := r.dirFor(e.FilePath)
	constructed := ""
	for _, n := range r.cachedFindNodesByNameInRepoForEdge(name, r.callerRepoPrefix(e), e) {
		if n.Kind != graph.KindFunction {
			continue
		}
		dir := r.dirFor(n.FilePath)
		visible := dir == callerDir
		if name != ctor && !visible {
			_, visible = r.reachableDirsByFile[e.FilePath][dir]
		}
		if !visible {
			continue
		}
		result := r.goFirstResultType(n.ID)
		if result == "" || (constructed != "" && constructed != result) {
			return ""
		}
		constructed = result
	}
	return constructed
}

// goPackageVarMethod finds the method of a Go call on a package variable, such as
// `logger.Infof()` with `var logger = grpclog.Component("core")`. The function
// that made the value tells its type. settled reports that the call is decided:
// with a nil method, the value is from the standard library.
func (r *Resolver) goPackageVarMethod(e *graph.Edge, candidates []*graph.Node) (method *graph.Node, settled bool) {
	name, _ := e.Meta[graph.MetaGoReceiverVar].(string)
	caller := r.cachedGetNode(e.From)
	if name == "" || caller == nil {
		return nil, false
	}
	callerDir, repo := r.dirFor(e.FilePath), r.callerRepoPrefix(e)
	var made *graph.Node
	for _, v := range r.cachedFindNodesByNameInRepoForEdge(name, repo, e) {
		if v.Kind != graph.KindVariable || r.dirFor(v.FilePath) != callerDir || v.Meta[graph.MetaGoPackage] != caller.Meta[graph.MetaGoPackage] {
			continue
		}
		ctor, _ := v.Meta[graph.MetaGoVarConstructor].(string)
		importPath, _ := v.Meta[graph.MetaGoVarConstructorImport].(string)
		if r.goOutsideRepo(e, importPath, candidates) {
			return nil, true
		}
		// Files for different systems can each declare the variable.
		found := r.goMethodOfResult(e, ctor, importPath, callerDir, repo, candidates)
		if found == nil || made != nil && made != found {
			return nil, false
		}
		made = found
	}
	return made, made != nil
}

// goMethodOfResult returns the candidate that is a method of what the function
// ctor returns. Its type is in the folder of ctor.
func (r *Resolver) goMethodOfResult(e *graph.Edge, ctor, importPath, callerDir, repo string, candidates []*graph.Node) *graph.Node {
	for _, f := range r.cachedFindNodesByNameInRepoForEdge(ctor[strings.LastIndex(ctor, ".")+1:], repo, e) {
		dir := r.dirFor(f.FilePath)
		if f.Kind != graph.KindFunction {
			continue
		}
		if importPath == "" && dir != callerDir || importPath != "" && !r.goImportIn(dir, repo, importPath) {
			continue
		}
		typ, _ := f.Meta[graph.MetaGoReturnedType].(string)
		if typ == "" {
			typ = r.goFirstResultType(f.ID)
		}
		for _, c := range candidates {
			if typ != "" && c.Kind == graph.KindMethod && nodeReceiverType(c) == typ && r.dirFor(c.FilePath) == dir {
				return c
			}
		}
	}
	return nil
}

// goImportIn reports whether dir is the folder of importPath, a package of the
// repository's own module or a vendored one.
func (r *Resolver) goImportIn(dir, repo, importPath string) bool {
	module := r.goModules[repo]
	if rest, own := strings.CutPrefix(importPath, module); own && module != "" && (rest == "" || rest[0] == '/') {
		return strings.Trim(strings.TrimPrefix(dir, repo), "/") == strings.Trim(rest, "/")
	}
	return goFolderHolds(dir, repo, module, importPath)
}

// goReceiverImport returns the import path of the package that the receiver of a
// Go call is from: that of the parameter's type, or of the constructor that made it.
// For the link of a parameter to its type it is the import of the type.
func goReceiverImport(e *graph.Edge) string {
	for _, key := range [...]string{"receiver_import", "receiver_ctor_import", graph.MetaParamTypeImport} {
		if path, _ := e.Meta[key].(string); path != "" {
			return path
		}
	}
	return ""
}

// goStdlibReceiver reports whether the receiver of a Go call is from the standard
// library. A type of the repository that has the same name is another one then:
// neither `t *time.Timer` nor `time.NewTimer()` is a Timer of ours.
func goStdlibReceiver(e *graph.Edge) bool {
	return isGoStdlibImport(goReceiverImport(e))
}

// GoReceiverElsewhere reports whether the receiver of a Go call is from another
// package than target, an earlier target of the call: one of the two belongs to a
// type of the standard library and the other to a type of the same name elsewhere.
func GoReceiverElsewhere(e *graph.Edge, target *graph.Node) bool {
	importPath := goReceiverImport(e)
	if importPath == "" && e.Meta[graph.MetaGoOwnType] == nil {
		return false
	}
	outside, external := strings.CutPrefix(target.ID, "ext::go:")
	if isGoStdlibImport(importPath) {
		return !external
	}
	from, member, _ := strings.Cut(outside, "::")
	owner, _, _ := strings.Cut(member, ".")
	receiver, _ := e.Meta["receiver_type"].(string)
	return external && owner == receiver && isGoStdlibImport(from)
}

// goOutsideRepo reports whether importPath is of the standard library and none of
// the candidates is in that package, as one can be in the sources of Go itself.
func (r *Resolver) goOutsideRepo(e *graph.Edge, importPath string, candidates []*graph.Node) bool {
	if !isGoStdlibImport(importPath) {
		return false
	}
	repo := r.callerRepoPrefix(e)
	return !slices.ContainsFunc(candidates, func(c *graph.Node) bool {
		return goFolderHolds(r.dirFor(c.FilePath), repo, r.goModules[repo], importPath)
	})
}

// goOwnType tells where the type of a parameter that is written without a package is
// declared. It is missing while its file is gone: a type of that name in another
// package isn't the one the call means, and would keep the link when the file is back.
type goOwnType struct {
	missing bool
	dirs    []string // of the dot imports it may be from, if the package has no such type
}

func (o goOwnType) mayBeIn(dir string) bool {
	return len(o.dirs) == 0 || slices.Contains(o.dirs, dir)
}

func (r *Resolver) goOwnType(e *graph.Edge) goOwnType {
	name, _ := e.Meta[graph.MetaGoOwnType].(string)
	if name == "" {
		return goOwnType{}
	}
	types, known := r.goTypesSeenBy(e, name, r.cachedFindNodesByNameInRepoForEdge(name, r.callerRepoPrefix(e), e))
	if !known {
		return goOwnType{}
	}
	own := goOwnType{missing: len(types) == 0}
	for _, t := range types {
		dir := r.dirFor(t.FilePath)
		if dir == r.dirFor(e.FilePath) {
			return goOwnType{} // it may be an alias of a type elsewhere, or embed one
		}
		own.dirs = append(own.dirs, dir)
	}
	return own
}

// goOwnTypeMissing reports whether the receiver of a Go call has a type that is
// written without a package, and neither the caller's package has it nor can a dot
// import bring it from another repository.
func (cr *CrossRepoResolver) goOwnTypeMissing(e *graph.Edge) bool {
	name, _ := e.Meta[graph.MetaGoOwnType].(string)
	if name == "" {
		return false
	}
	for _, c := range cr.scopedCandidates(e, name) {
		if (c.Kind == graph.KindType || c.Kind == graph.KindInterface) && filePathDir(c.FilePath) == filePathDir(e.FilePath) {
			return false
		}
	}
	for _, imported := range cr.graph.GetOutEdges(e.FilePath) {
		if imported.Kind != graph.EdgeContains || !strings.HasPrefix(imported.To, e.FilePath+"::import::") {
			continue
		}
		if n := cr.cachedGetNode(imported.To); n != nil && n.Meta["alias"] == "." {
			return false
		}
	}
	return true
}

// goFirstResultType returns the name of the first type that a Go function returns.
func (r *Resolver) goFirstResultType(functionID string) string {
	for _, edge := range r.graph.GetOutEdges(functionID) {
		if edge == nil || edge.Kind != graph.EdgeReturns {
			continue
		}
		if position, ok := metaIntValue(edge.Meta["position"]); !ok || position != 0 {
			continue
		}
		if name := graph.UnresolvedName(edge.To); name != "" {
			return name[strings.LastIndex(name, ".")+1:]
		}
		if n := r.cachedGetNode(edge.To); n != nil {
			return n.Name
		}
	}
	return ""
}
