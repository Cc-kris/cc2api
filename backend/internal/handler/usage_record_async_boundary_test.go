package handler

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"
)

// Gin contexts, response writers, and pooled/mutable HTTP requests belong to
// their request. Enforce the async boundary across all usage entry points in
// package handler using full go/types type information so local aliases,
// extracted fields, wrapper structs, and multi-hop task variables cannot bypass
// the check.
func TestUsageRecordTasksDoNotCaptureGinContext(t *testing.T) {
	_, filename, _, ok := runtime.Caller(0)
	require.True(t, ok)

	cfg := &packages.Config{
		Mode:       packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:        filepath.Dir(filename),
		BuildFlags: []string{"-tags=unit"},
	}
	pkgs, err := packages.Load(cfg, ".")
	require.NoError(t, err)
	require.Len(t, pkgs, 1)
	pkg := pkgs[0]
	for _, pkgErr := range pkg.Errors {
		t.Fatalf("failed to load handler package for async boundary check: %v", pkgErr)
	}

	violations := checkAsyncUsageBoundaries(pkg.Fset, pkg.Syntax, pkg.TypesInfo)
	for _, violation := range violations {
		t.Error(violation)
	}
}

func TestUsageRecordAsyncBoundaryCheckerDetectsAliasesAndWrappers(t *testing.T) {
	const header = `package synthetic

import (
	"context"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type handlerStub struct{}

var _ http.ResponseWriter

func (*handlerStub) submitUsageRecordTask(context.Context, service.UsageRecordTask) {}
func (*handlerStub) submitMandatoryUsageRecordTask(context.Context, service.UsageRecordTask) {}
func (*handlerStub) submitOpenAIUsageRecordTask(context.Context, any, service.UsageRecordTask) {}
`

	cases := []struct {
		name           string
		body           string
		wantViolations []string
	}{
		{
			name: "local_alias_to_gin_context",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	ctxAlias := c
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = ctxAlias
	})
}`,
			wantViolations: []string{`"ctxAlias"`, "*gin.Context"},
		},
		{
			name: "extracted_gin_response_writer",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	w := c.Writer
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = w
	})
}`,
			wantViolations: []string{`"w"`, "gin.ResponseWriter"},
		},
		{
			name: "extracted_http_request",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	req := c.Request
	h.submitMandatoryUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = req
	})
}`,
			wantViolations: []string{`"req"`, "*http.Request"},
		},
		{
			name: "extracted_http_response_writer",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	var rw http.ResponseWriter = c.Writer
	h.submitMandatoryUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = rw
	})
}`,
			wantViolations: []string{`"rw"`, "http.ResponseWriter"},
		},
		{
			name: "struct_wrapper_holding_gin_context",
			body: `
type ctxHolder struct {
	ctx *gin.Context
}
func (h *handlerStub) Handle(c *gin.Context) {
	holder := ctxHolder{ctx: c}
	h.submitOpenAIUsageRecordTask(context.Background(), nil, func(ctx context.Context) {
		_ = holder
	})
}`,
			wantViolations: []string{`"holder"`, "*gin.Context"},
		},
		{
			name: "multi_hop_task_variable_alias",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	ctxAlias := c
	taskFn := func(ctx context.Context) {
		_ = ctxAlias
	}
	taskAlias := taskFn
	var finalTask service.UsageRecordTask = taskAlias
	h.submitUsageRecordTask(context.Background(), finalTask)
}`,
			wantViolations: []string{`"ctxAlias"`, "*gin.Context"},
		},
		{
			name: "named_and_alias_types_over_gin_context",
			body: `
type namedCtx *gin.Context
type aliasCtx = *gin.Context
func (h *handlerStub) Handle(c *gin.Context) {
	nc := namedCtx(c)
	var ac aliasCtx = c
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = nc
		_ = ac
	})
}`,
			wantViolations: []string{`"nc"`, `"ac"`, "*gin.Context"},
		},
		{
			name: "transitive_helper_closure_capturing_gin_context",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	readUA := func() string { return c.GetHeader("User-Agent") }
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = readUA()
	})
}`,
			wantViolations: []string{`"c"`, "*gin.Context"},
		},
		{
			name: "immutable_scalar_snapshot_is_allowed",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	ua := c.GetHeader("User-Agent")
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = ua
	})
}`,
			wantViolations: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, tc.name+".go", header+tc.body, 0)
			require.NoError(t, err)

			info := &types.Info{
				Types: make(map[ast.Expr]types.TypeAndValue),
				Defs:  make(map[*ast.Ident]types.Object),
				Uses:  make(map[*ast.Ident]types.Object),
			}
			conf := types.Config{Importer: newSyntheticAsyncBoundaryImporter()}
			_, err = conf.Check("synthetic", fset, []*ast.File{file}, info)
			require.NoError(t, err)

			violations := checkAsyncUsageBoundaries(fset, []*ast.File{file}, info)
			if len(tc.wantViolations) == 0 {
				require.Empty(t, violations)
				return
			}
			require.NotEmpty(t, violations, "expected checker to flag forbidden capture")
			joined := strings.Join(violations, "\n")
			for _, substr := range tc.wantViolations {
				require.Contains(t, joined, substr, "violations:\n%s", joined)
			}
		})
	}
}

func checkAsyncUsageBoundaries(fset *token.FileSet, files []*ast.File, info *types.Info) []string {
	varFuncLits := make(map[types.Object][]*ast.FuncLit)
	varAliases := make(map[types.Object][]types.Object)

	recordBinding := func(lhs ast.Expr, rhs ast.Expr) {
		ident, ok := lhs.(*ast.Ident)
		if !ok || ident.Name == "_" {
			return
		}
		lhsObj := info.ObjectOf(ident)
		if lhsObj == nil {
			return
		}
		unwrapped := unwrapExpr(rhs, info)
		switch v := unwrapped.(type) {
		case *ast.FuncLit:
			varFuncLits[lhsObj] = append(varFuncLits[lhsObj], v)
		case *ast.Ident:
			if rhsObj := info.ObjectOf(v); rhsObj != nil {
				varAliases[lhsObj] = append(varAliases[lhsObj], rhsObj)
			}
		}
	}

	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.AssignStmt:
				if len(n.Lhs) == len(n.Rhs) {
					for i := range n.Lhs {
						recordBinding(n.Lhs[i], n.Rhs[i])
					}
				}
			case *ast.ValueSpec:
				if len(n.Names) == len(n.Values) {
					for i := range n.Names {
						recordBinding(n.Names[i], n.Values[i])
					}
				}
			}
			return true
		})
	}

	var resolveObjFuncLits func(obj types.Object, visited map[types.Object]bool) []*ast.FuncLit
	resolveObjFuncLits = func(obj types.Object, visited map[types.Object]bool) []*ast.FuncLit {
		if obj == nil || visited[obj] {
			return nil
		}
		visited[obj] = true
		var out []*ast.FuncLit
		out = append(out, varFuncLits[obj]...)
		for _, next := range varAliases[obj] {
			out = append(out, resolveObjFuncLits(next, visited)...)
		}
		return out
	}

	resolveExprFuncLits := func(expr ast.Expr) []*ast.FuncLit {
		unwrapped := unwrapExpr(expr, info)
		switch v := unwrapped.(type) {
		case *ast.FuncLit:
			return []*ast.FuncLit{v}
		case *ast.Ident:
			return resolveObjFuncLits(info.ObjectOf(v), make(map[types.Object]bool))
		default:
			return nil
		}
	}

	// Collect all FuncLits passed to async usage submission functions or typed
	// as service.UsageRecordTask.
	var targets []*ast.FuncLit
	seenTarget := make(map[*ast.FuncLit]bool)
	addTarget := func(lit *ast.FuncLit) {
		if lit != nil && !seenTarget[lit] {
			seenTarget[lit] = true
			targets = append(targets, lit)
		}
	}

	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.CallExpr:
				if isAsyncUsageSubmissionCall(n.Fun) {
					for _, arg := range n.Args {
						for _, lit := range resolveExprFuncLits(arg) {
							addTarget(lit)
						}
					}
				}
			case *ast.ValueSpec:
				if n.Type != nil && isUsageRecordTaskType(info.TypeOf(n.Type)) {
					for _, val := range n.Values {
						for _, lit := range resolveExprFuncLits(val) {
							addTarget(lit)
						}
					}
				}
			case *ast.AssignStmt:
				if len(n.Lhs) == len(n.Rhs) {
					for i := range n.Lhs {
						if isUsageRecordTaskType(info.TypeOf(n.Lhs[i])) {
							for _, lit := range resolveExprFuncLits(n.Rhs[i]) {
								addTarget(lit)
							}
						}
					}
				}
			}
			return true
		})
	}

	var violations []string
	reported := make(map[string]bool)
	var inspectLit func(lit *ast.FuncLit, visitedLits map[*ast.FuncLit]bool)
	inspectLit = func(lit *ast.FuncLit, visitedLits map[*ast.FuncLit]bool) {
		if lit == nil || lit.Body == nil || visitedLits[lit] {
			return
		}
		visitedLits[lit] = true
		ast.Inspect(lit.Body, func(node ast.Node) bool {
			ident, ok := node.(*ast.Ident)
			if !ok {
				return true
			}
			obj := info.Uses[ident]
			v, ok := obj.(*types.Var)
			if !ok || v.IsField() {
				return true
			}
			// Only check free variables defined outside this FuncLit.
			if v.Pos().IsValid() && v.Pos() >= lit.Pos() && v.Pos() <= lit.End() {
				return true
			}
			if forbidden := findForbiddenAsyncType(v.Type(), make(map[types.Type]bool)); forbidden != "" {
				pos := fset.Position(ident.Pos())
				key := fmt.Sprintf("%s:%d:%s", pos.Filename, pos.Line, v.Name())
				if !reported[key] {
					reported[key] = true
					violations = append(violations, fmt.Sprintf(
						"%s: usage task captures %q (type %s containing forbidden %s); snapshot immutable fields before submitting",
						pos, v.Name(), v.Type(), forbidden,
					))
				}
				return true
			}
			// Transitively inspect local helper closures captured by the usage task.
			for _, helperLit := range resolveObjFuncLits(v, make(map[types.Object]bool)) {
				inspectLit(helperLit, visitedLits)
			}
			return true
		})
	}

	for _, lit := range targets {
		inspectLit(lit, make(map[*ast.FuncLit]bool))
	}
	return violations
}

func unwrapExpr(expr ast.Expr, info *types.Info) ast.Expr {
	for expr != nil {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.CallExpr:
			if len(e.Args) == 1 {
				if tv, ok := info.Types[e.Fun]; ok && tv.IsType() {
					expr = e.Args[0]
					continue
				}
			}
			return expr
		default:
			return expr
		}
	}
	return expr
}

func isAsyncUsageSubmissionCall(fun ast.Expr) bool {
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		switch f.Sel.Name {
		case "submitUsageRecordTask", "submitMandatoryUsageRecordTask", "submitOpenAIUsageRecordTask":
			return true
		case "Submit":
			if inner, ok := f.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "usageRecordWorkerPool" {
				return true
			}
		}
	case *ast.Ident:
		if f.Name == "wrapUsageRecordTaskInflight" {
			return true
		}
	}
	return false
}

func isUsageRecordTaskType(t types.Type) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	named, ok := t.(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Name() == "UsageRecordTask" && strings.HasSuffix(named.Obj().Pkg().Path(), "/internal/service")
}

func findForbiddenAsyncType(t types.Type, seen map[types.Type]bool) string {
	if t == nil {
		return ""
	}
	t = types.Unalias(t)
	if seen[t] {
		return ""
	}
	seen[t] = true

	switch u := t.(type) {
	case *types.Pointer:
		if elem := types.Unalias(u.Elem()); elem != nil {
			if named, ok := elem.(*types.Named); ok {
				if bad := matchForbiddenNamedType(named, true); bad != "" {
					return bad
				}
			}
		}
		return findForbiddenAsyncType(u.Elem(), seen)
	case *types.Named:
		if bad := matchForbiddenNamedType(u, false); bad != "" {
			return bad
		}
		return findForbiddenAsyncType(u.Underlying(), seen)
	case *types.Slice:
		return findForbiddenAsyncType(u.Elem(), seen)
	case *types.Array:
		return findForbiddenAsyncType(u.Elem(), seen)
	case *types.Chan:
		return findForbiddenAsyncType(u.Elem(), seen)
	case *types.Map:
		if bad := findForbiddenAsyncType(u.Key(), seen); bad != "" {
			return bad
		}
		return findForbiddenAsyncType(u.Elem(), seen)
	case *types.Struct:
		for i := 0; i < u.NumFields(); i++ {
			if bad := findForbiddenAsyncType(u.Field(i).Type(), seen); bad != "" {
				return bad
			}
		}
	case *types.Interface:
		for i := 0; i < u.NumEmbeddeds(); i++ {
			if bad := findForbiddenAsyncType(u.EmbeddedType(i), seen); bad != "" {
				return bad
			}
		}
	}
	return ""
}

func matchForbiddenNamedType(named *types.Named, pointer bool) string {
	obj := named.Obj()
	if obj == nil || obj.Pkg() == nil {
		return ""
	}
	pkgPath := obj.Pkg().Path()
	name := obj.Name()
	switch {
	case pkgPath == "github.com/gin-gonic/gin" && name == "Context":
		if pointer {
			return "*gin.Context"
		}
		return "gin.Context"
	case pkgPath == "github.com/gin-gonic/gin" && name == "ResponseWriter":
		return "gin.ResponseWriter"
	case pkgPath == "net/http" && name == "Request":
		if pointer {
			return "*http.Request"
		}
		return "http.Request"
	case pkgPath == "net/http" && name == "ResponseWriter":
		return "http.ResponseWriter"
	default:
		return ""
	}
}

type syntheticAsyncBoundaryImporter struct {
	pkgs map[string]*types.Package
}

func (i *syntheticAsyncBoundaryImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := i.pkgs[path]; ok {
		return pkg, nil
	}
	return nil, fmt.Errorf("unexpected synthetic import %q", path)
}

func newSyntheticAsyncBoundaryImporter() *syntheticAsyncBoundaryImporter {
	// Minimal stub for context.Context + context.Background().
	ctxPkg := types.NewPackage("context", "context")
	ctxIface := types.NewInterfaceType(nil, nil).Complete()
	ctxType := types.NewNamed(types.NewTypeName(token.NoPos, ctxPkg, "Context", nil), ctxIface, nil)
	ctxPkg.Scope().Insert(ctxType.Obj())
	ctxPkg.Scope().Insert(types.NewFunc(token.NoPos, ctxPkg, "Background",
		types.NewSignatureType(nil, nil, nil, nil, types.NewTuple(types.NewVar(token.NoPos, ctxPkg, "", ctxType)), false)))
	ctxPkg.MarkComplete()

	// Minimal stub for net/http.Request and net/http.ResponseWriter.
	httpPkg := types.NewPackage("net/http", "http")
	httpReqType := types.NewNamed(types.NewTypeName(token.NoPos, httpPkg, "Request", nil), types.NewStruct(nil, nil), nil)
	httpRWType := types.NewNamed(types.NewTypeName(token.NoPos, httpPkg, "ResponseWriter", nil), types.NewInterfaceType(nil, nil).Complete(), nil)
	httpPkg.Scope().Insert(httpReqType.Obj())
	httpPkg.Scope().Insert(httpRWType.Obj())
	httpPkg.MarkComplete()

	// Minimal stub for github.com/gin-gonic/gin.Context and ResponseWriter.
	ginPkg := types.NewPackage("github.com/gin-gonic/gin", "gin")
	ginRWType := types.NewNamed(types.NewTypeName(token.NoPos, ginPkg, "ResponseWriter", nil),
		types.NewInterfaceType(nil, []types.Type{httpRWType}).Complete(), nil)
	ginCtxStruct := types.NewStruct([]*types.Var{
		types.NewField(token.NoPos, ginPkg, "Request", types.NewPointer(httpReqType), false),
		types.NewField(token.NoPos, ginPkg, "Writer", ginRWType, false),
	}, nil)
	ginCtxType := types.NewNamed(types.NewTypeName(token.NoPos, ginPkg, "Context", nil), ginCtxStruct, nil)
	ginCtxType.AddMethod(types.NewFunc(token.NoPos, ginPkg, "GetHeader",
		types.NewSignatureType(
			types.NewVar(token.NoPos, ginPkg, "c", types.NewPointer(ginCtxType)),
			nil, nil,
			types.NewTuple(types.NewVar(token.NoPos, ginPkg, "key", types.Typ[types.String])),
			types.NewTuple(types.NewVar(token.NoPos, ginPkg, "", types.Typ[types.String])),
			false,
		),
	))
	ginPkg.Scope().Insert(ginRWType.Obj())
	ginPkg.Scope().Insert(ginCtxType.Obj())
	ginPkg.MarkComplete()

	// Minimal stub for internal/service.UsageRecordTask.
	svcPkg := types.NewPackage("github.com/Wei-Shaw/sub2api/internal/service", "service")
	taskSig := types.NewSignatureType(nil, nil, nil,
		types.NewTuple(types.NewVar(token.NoPos, svcPkg, "ctx", ctxType)), nil, false)
	taskType := types.NewNamed(types.NewTypeName(token.NoPos, svcPkg, "UsageRecordTask", nil), taskSig, nil)
	svcPkg.Scope().Insert(taskType.Obj())
	svcPkg.MarkComplete()

	return &syntheticAsyncBoundaryImporter{
		pkgs: map[string]*types.Package{
			"context":                                  ctxPkg,
			"net/http":                                 httpPkg,
			"github.com/gin-gonic/gin":                 ginPkg,
			"github.com/Wei-Shaw/sub2api/internal/service": svcPkg,
		},
	}
}
