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
			name: "multi_hop_bound_method_value",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	getHeader := c.GetHeader
	readHeader := getHeader
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = readHeader("User-Agent")
	})
}`,
			wantViolations: []string{`"readHeader"`, "bound method value", "*gin.Context"},
		},
		{
			name: "direct_bound_method_value_in_closure",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = c.GetHeader
	})
}`,
			wantViolations: []string{"bound method value", "*gin.Context"},
		},
		{
			name: "interface_boxed_any_multi_hop",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	var alias any = c
	alias2 := alias
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = alias2
	})
}`,
			wantViolations: []string{`"alias2"`, "*gin.Context"},
		},
		{
			name: "custom_interface_and_bound_method_value",
			body: `
type customHeaderReader interface {
	GetHeader(string) string
}
func (h *handlerStub) Handle(c *gin.Context) {
	var i customHeaderReader = c
	getHeader := i.GetHeader
	readHeader := getHeader
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = readHeader
	})
}`,
			wantViolations: []string{`"readHeader"`, "bound method value", "*gin.Context"},
		},
		{
			name: "interface_conversion_and_containers_holding_gin_context",
			body: `
type wrapperAny struct {
	v any
}
func (h *handlerStub) Handle(c *gin.Context) {
	boxed := any(c)
	arr := []any{c}
	elem := arr[0]
	m := map[string]any{"c": c}
	mv, _ := m["c"]
	s := wrapperAny{v: c}
	sv := s.v
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = boxed
		_ = elem
		_ = mv
		_ = sv
	})
}`,
			wantViolations: []string{`"boxed"`, `"elem"`, `"mv"`, `"sv"`, "*gin.Context"},
		},
		{
			name: "boxed_closure_capturing_tainted_alias",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	var alias any = c
	var fn any = func() any { return alias }
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = fn
	})
}`,
			wantViolations: []string{`"fn"`, "*gin.Context"},
		},
		{
			name: "out_of_order_fixed_point_taint_propagation",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	var alias any
	var alias2 any
	for i := 0; i < 2; i++ {
		if i == 1 {
			alias2 = alias
		} else {
			alias = c
		}
	}
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = alias2
	})
}`,
			wantViolations: []string{`"alias2"`, "*gin.Context"},
		},
		{
			name: "bound_method_value_submitted_directly_as_task",
			body: `
type ctxTaskRunner struct {
	c *gin.Context
}
func (r ctxTaskRunner) Run(ctx context.Context) {
	_ = r.c
}
func (h *handlerStub) Handle(c *gin.Context) {
	runner := ctxTaskRunner{c: c}
	task := runner.Run
	h.submitUsageRecordTask(context.Background(), task)
}`,
			wantViolations: []string{"bound method value", "*gin.Context"},
		},
		{
			name: "immutable_scalar_snapshot_is_allowed",
			body: `
func (h *handlerStub) Handle(c *gin.Context) {
	ua := c.GetHeader("User-Agent")
	var boxedUA any = c.GetHeader("User-Agent")
	h.submitUsageRecordTask(context.Background(), func(ctx context.Context) {
		_ = ua
		_ = boxedUA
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
				Types:      make(map[ast.Expr]types.TypeAndValue),
				Defs:       make(map[*ast.Ident]types.Object),
				Uses:       make(map[*ast.Ident]types.Object),
				Selections: make(map[*ast.SelectorExpr]*types.Selection),
				Implicits:  make(map[ast.Node]types.Object),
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

	// Fixed-point taint propagation for bound method values (types.MethodVal),
	// interface boxing (any / custom interfaces), composite wrappers, slices/maps,
	// addresses, and local closures capturing forbidden/tainted objects.
	taintedObjects := computeTaintedAsyncObjects(files, info)

	// Collect all FuncLits (and tainted non-FuncLit task expressions) passed to
	// async usage submission functions or typed as service.UsageRecordTask.
	var targets []*ast.FuncLit
	seenTarget := make(map[*ast.FuncLit]bool)
	addTarget := func(lit *ast.FuncLit) {
		if lit != nil && !seenTarget[lit] {
			seenTarget[lit] = true
			targets = append(targets, lit)
		}
	}

	var violations []string
	reported := make(map[string]bool)
	addViolation := func(pos token.Pos, keySuffix, msg string) {
		p := fset.Position(pos)
		key := fmt.Sprintf("%s:%d:%s", p.Filename, p.Line, keySuffix)
		if !reported[key] {
			reported[key] = true
			violations = append(violations, fmt.Sprintf("%s: %s", p, msg))
		}
	}

	inspectTaskExpr := func(expr ast.Expr) {
		lits := resolveExprFuncLits(expr)
		for _, lit := range lits {
			addTarget(lit)
		}
		if len(lits) == 0 {
			if reason := exprTaintReason(expr, info, taintedObjects, false, make(map[*ast.FuncLit]bool)); reason != "" {
				addViolation(expr.Pos(), "task-expr", fmt.Sprintf(
					"usage task expression retains tainted reference (%s); snapshot immutable fields before submitting",
					reason,
				))
			}
		}
	}

	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.CallExpr:
				if isAsyncUsageSubmissionCall(n.Fun) {
					for _, arg := range n.Args {
						if isTaskArgExpr(arg, info) {
							inspectTaskExpr(arg)
						} else {
							for _, lit := range resolveExprFuncLits(arg) {
								addTarget(lit)
							}
						}
					}
				}
			case *ast.ValueSpec:
				if n.Type != nil && isUsageRecordTaskType(info.TypeOf(n.Type)) {
					for _, val := range n.Values {
						inspectTaskExpr(val)
					}
				}
			case *ast.AssignStmt:
				if len(n.Lhs) == len(n.Rhs) {
					for i := range n.Lhs {
						if isUsageRecordTaskType(info.TypeOf(n.Lhs[i])) {
							inspectTaskExpr(n.Rhs[i])
						}
					}
				}
			}
			return true
		})
	}

	var inspectLit func(lit *ast.FuncLit, visitedLits map[*ast.FuncLit]bool)
	inspectLit = func(lit *ast.FuncLit, visitedLits map[*ast.FuncLit]bool) {
		if lit == nil || lit.Body == nil || visitedLits[lit] {
			return
		}
		visitedLits[lit] = true
		callFuns := collectCallFuns(lit.Body)
		ast.Inspect(lit.Body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.SelectorExpr:
				if callFuns[n] {
					return true
				}
				if sel := info.Selections[n]; sel != nil && sel.Kind() == types.MethodVal {
					if reason := exprTaintReason(n, info, taintedObjects, false, make(map[*ast.FuncLit]bool)); reason != "" {
						addViolation(n.Pos(), "methodval:"+n.Sel.Name, fmt.Sprintf(
							"usage task captures %s; snapshot immutable fields before submitting",
							reason,
						))
					}
				}
				return true
			case *ast.Ident:
				obj := info.Uses[n]
				v, ok := obj.(*types.Var)
				if !ok || v.IsField() {
					return true
				}
				// Only check free variables defined outside this FuncLit.
				if v.Pos().IsValid() && v.Pos() >= lit.Pos() && v.Pos() <= lit.End() {
					return true
				}
				if forbidden := findForbiddenAsyncType(v.Type(), make(map[types.Type]bool)); forbidden != "" {
					addViolation(n.Pos(), v.Name(), fmt.Sprintf(
						"usage task captures %q (type %s containing forbidden %s); snapshot immutable fields before submitting",
						v.Name(), v.Type(), forbidden,
					))
					return true
				}
				if reason, ok := taintedObjects[v]; ok {
					addViolation(n.Pos(), v.Name(), fmt.Sprintf(
						"usage task captures %q (type %s, tainted by %s); snapshot immutable fields before submitting",
						v.Name(), v.Type(), reason,
					))
				}
				// Transitively inspect local helper closures captured by the usage task.
				for _, helperLit := range resolveObjFuncLits(v, make(map[types.Object]bool)) {
					inspectLit(helperLit, visitedLits)
				}
			}
			return true
		})
	}

	for _, lit := range targets {
		inspectLit(lit, make(map[*ast.FuncLit]bool))
	}
	return violations
}

func computeTaintedAsyncObjects(files []*ast.File, info *types.Info) map[types.Object]string {
	tainted := make(map[types.Object]string)

	markTainted := func(obj types.Object, reason string) bool {
		if obj == nil || reason == "" {
			return false
		}
		if _, exists := tainted[obj]; exists {
			return false
		}
		tainted[obj] = reason
		return true
	}

	propagateBinding := func(lhs, rhs ast.Expr, commaOk bool) bool {
		if lhs == nil || rhs == nil {
			return false
		}
		if ident, ok := unwrapParen(lhs).(*ast.Ident); ok {
			if ident.Name == "_" {
				return false
			}
			if isPureScalarType(info.TypeOf(ident)) {
				return false
			}
			reason := exprTaintReason(rhs, info, tainted, commaOk, make(map[*ast.FuncLit]bool))
			return markTainted(info.ObjectOf(ident), reason)
		}
		rootObj := resolveAssignableRootObj(lhs, info)
		if rootObj == nil {
			return false
		}
		reason := exprTaintReason(rhs, info, tainted, commaOk, make(map[*ast.FuncLit]bool))
		return markTainted(rootObj, reason)
	}

	for {
		changed := false
		for _, file := range files {
			ast.Inspect(file, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.AssignStmt:
					switch {
					case len(n.Lhs) == len(n.Rhs):
						for i := range n.Lhs {
							if propagateBinding(n.Lhs[i], n.Rhs[i], false) {
								changed = true
							}
						}
					case len(n.Lhs) == 2 && len(n.Rhs) == 1 && isCommaOkExpr(n.Rhs[0]):
						if propagateBinding(n.Lhs[0], n.Rhs[0], true) {
							changed = true
						}
					}
				case *ast.ValueSpec:
					switch {
					case len(n.Names) == len(n.Values):
						for i := range n.Names {
							if propagateBinding(n.Names[i], n.Values[i], false) {
								changed = true
							}
						}
					case len(n.Names) == 2 && len(n.Values) == 1 && isCommaOkExpr(n.Values[0]):
						if propagateBinding(n.Names[0], n.Values[0], true) {
							changed = true
						}
					}
				case *ast.RangeStmt:
					if reason := exprTaintReason(n.X, info, tainted, false, make(map[*ast.FuncLit]bool)); reason != "" {
						if n.Value != nil && !isPureScalarType(info.TypeOf(n.Value)) {
							if markTainted(resolveAssignableRootObj(n.Value, info), reason) {
								changed = true
							}
						}
						if n.Key != nil && !isPureScalarType(info.TypeOf(n.Key)) {
							if markTainted(resolveAssignableRootObj(n.Key, info), reason) {
								changed = true
							}
						}
					}
				case *ast.TypeSwitchStmt:
					var switched ast.Expr
					switch a := n.Assign.(type) {
					case *ast.AssignStmt:
						if len(a.Rhs) == 1 {
							if ta, ok := unwrapParen(a.Rhs[0]).(*ast.TypeAssertExpr); ok {
								switched = ta.X
							}
						}
					case *ast.ExprStmt:
						if ta, ok := unwrapParen(a.X).(*ast.TypeAssertExpr); ok {
							switched = ta.X
						}
					}
					if switched != nil && n.Body != nil {
						if reason := exprTaintReason(switched, info, tainted, false, make(map[*ast.FuncLit]bool)); reason != "" {
							for _, stmt := range n.Body.List {
								if cc, ok := stmt.(*ast.CaseClause); ok {
									if obj := info.Implicits[cc]; obj != nil && !isPureScalarType(obj.Type()) {
										if markTainted(obj, reason) {
											changed = true
										}
									}
								}
							}
						}
					}
				case *ast.SendStmt:
					if reason := exprTaintReason(n.Value, info, tainted, false, make(map[*ast.FuncLit]bool)); reason != "" {
						if markTainted(resolveAssignableRootObj(n.Chan, info), reason) {
							changed = true
						}
					}
				}
				return true
			})
		}
		if !changed {
			break
		}
	}

	return tainted
}

func exprTaintReason(expr ast.Expr, info *types.Info, tainted map[types.Object]string, commaOk bool, visitedLits map[*ast.FuncLit]bool) string {
	if expr == nil {
		return ""
	}
	exprType := info.TypeOf(expr)
	if commaOk {
		if tuple, ok := exprType.(*types.Tuple); ok && tuple.Len() >= 1 {
			exprType = tuple.At(0).Type()
		}
	}
	if bad := findForbiddenAsyncType(exprType, make(map[types.Type]bool)); bad != "" {
		return bad
	}

	switch e := expr.(type) {
	case *ast.ParenExpr:
		return exprTaintReason(e.X, info, tainted, commaOk, visitedLits)
	case *ast.Ident:
		obj := info.ObjectOf(e)
		if obj == nil {
			return ""
		}
		if reason, ok := tainted[obj]; ok {
			return reason
		}
		if v, ok := obj.(*types.Var); ok && !v.IsField() {
			if bad := findForbiddenAsyncType(v.Type(), make(map[types.Type]bool)); bad != "" {
				return bad
			}
		}
		return ""
	case *ast.SelectorExpr:
		if sel := info.Selections[e]; sel != nil {
			switch sel.Kind() {
			case types.MethodVal:
				if reason := exprTaintReason(e.X, info, tainted, false, visitedLits); reason != "" {
					return fmt.Sprintf("bound method value (%s) retaining %s", e.Sel.Name, reason)
				}
				if bad := findForbiddenAsyncType(sel.Recv(), make(map[types.Type]bool)); bad != "" {
					return fmt.Sprintf("bound method value (%s) retaining %s", e.Sel.Name, bad)
				}
				return ""
			case types.MethodExpr:
				return ""
			case types.FieldVal:
				if isPureScalarType(exprType) {
					return ""
				}
				return exprTaintReason(e.X, info, tainted, false, visitedLits)
			}
		}
		if obj := info.Uses[e.Sel]; obj != nil {
			if reason, ok := tainted[obj]; ok {
				return reason
			}
			if v, ok := obj.(*types.Var); ok && !v.IsField() {
				if bad := findForbiddenAsyncType(v.Type(), make(map[types.Type]bool)); bad != "" {
					return bad
				}
			}
		}
		return ""
	case *ast.CallExpr:
		// Type conversion (e.g. any(c), customIface(c), namedCtx(c)).
		if len(e.Args) == 1 {
			if tv, ok := info.Types[e.Fun]; ok && tv.IsType() {
				if isPureScalarType(exprType) {
					return ""
				}
				return exprTaintReason(e.Args[0], info, tainted, false, visitedLits)
			}
		}
		// Builtin append retains any tainted element or backing slice.
		if ident, ok := unwrapParen(e.Fun).(*ast.Ident); ok {
			if b, ok := info.Uses[ident].(*types.Builtin); ok && b.Name() == "append" {
				if isPureScalarType(exprType) {
					return ""
				}
				for _, arg := range e.Args {
					if reason := exprTaintReason(arg, info, tainted, false, visitedLits); reason != "" {
						return reason
					}
				}
			}
		}
		// Regular function/method calls (e.g. c.GetHeader("User-Agent")) return
		// values whose own static types were already checked above.
		return ""
	case *ast.CompositeLit:
		isStruct := false
		if exprType != nil {
			t := types.Unalias(exprType)
			if ptr, ok := t.(*types.Pointer); ok {
				t = types.Unalias(ptr.Elem())
			}
			_, isStruct = t.Underlying().(*types.Struct)
		}
		for _, elt := range e.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if !isStruct {
					if reason := exprTaintReason(kv.Key, info, tainted, false, visitedLits); reason != "" {
						return reason
					}
				}
				if reason := exprTaintReason(kv.Value, info, tainted, false, visitedLits); reason != "" {
					return reason
				}
				continue
			}
			if reason := exprTaintReason(elt, info, tainted, false, visitedLits); reason != "" {
				return reason
			}
		}
		return ""
	case *ast.IndexExpr:
		if isPureScalarType(exprType) {
			return ""
		}
		return exprTaintReason(e.X, info, tainted, false, visitedLits)
	case *ast.SliceExpr:
		if isPureScalarType(exprType) {
			return ""
		}
		return exprTaintReason(e.X, info, tainted, false, visitedLits)
	case *ast.TypeAssertExpr:
		if isPureScalarType(exprType) {
			return ""
		}
		return exprTaintReason(e.X, info, tainted, false, visitedLits)
	case *ast.UnaryExpr:
		switch e.Op {
		case token.AND:
			if sel, ok := unwrapParen(e.X).(*ast.SelectorExpr); ok {
				if s := info.Selections[sel]; s != nil && s.Kind() == types.FieldVal {
					if reason := exprTaintReason(sel.X, info, tainted, false, visitedLits); reason != "" {
						return reason
					}
				}
			}
			return exprTaintReason(e.X, info, tainted, false, visitedLits)
		case token.ARROW:
			if isPureScalarType(exprType) {
				return ""
			}
			return exprTaintReason(e.X, info, tainted, false, visitedLits)
		}
		return ""
	case *ast.StarExpr:
		if isPureScalarType(exprType) {
			return ""
		}
		return exprTaintReason(e.X, info, tainted, false, visitedLits)
	case *ast.FuncLit:
		return funcLitTaintReason(e, info, tainted, visitedLits)
	default:
		return ""
	}
}

func funcLitTaintReason(lit *ast.FuncLit, info *types.Info, tainted map[types.Object]string, visitedLits map[*ast.FuncLit]bool) string {
	if lit == nil || lit.Body == nil || visitedLits[lit] {
		return ""
	}
	visitedLits[lit] = true
	defer delete(visitedLits, lit)

	callFuns := collectCallFuns(lit.Body)
	var found string
	ast.Inspect(lit.Body, func(node ast.Node) bool {
		if found != "" {
			return false
		}
		switch n := node.(type) {
		case *ast.Ident:
			obj := info.Uses[n]
			v, ok := obj.(*types.Var)
			if !ok || v.IsField() {
				return true
			}
			if v.Pos().IsValid() && v.Pos() >= lit.Pos() && v.Pos() <= lit.End() {
				return true
			}
			if bad := findForbiddenAsyncType(v.Type(), make(map[types.Type]bool)); bad != "" {
				found = fmt.Sprintf("closure capturing %q (%s)", v.Name(), bad)
				return false
			}
			if reason, ok := tainted[v]; ok {
				found = fmt.Sprintf("closure capturing %q (%s)", v.Name(), reason)
				return false
			}
		case *ast.SelectorExpr:
			if callFuns[n] {
				return true
			}
			if sel := info.Selections[n]; sel != nil && sel.Kind() == types.MethodVal {
				if reason := exprTaintReason(n, info, tainted, false, visitedLits); reason != "" {
					found = reason
					return false
				}
			}
		}
		return true
	})
	return found
}

func collectCallFuns(root ast.Node) map[ast.Expr]bool {
	callFuns := make(map[ast.Expr]bool)
	ast.Inspect(root, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			callFuns[unwrapParen(call.Fun)] = true
		}
		return true
	})
	return callFuns
}

func unwrapParen(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

func isCommaOkExpr(expr ast.Expr) bool {
	switch e := unwrapParen(expr).(type) {
	case *ast.IndexExpr, *ast.TypeAssertExpr:
		return true
	case *ast.UnaryExpr:
		return e.Op == token.ARROW
	default:
		return false
	}
}

func resolveAssignableRootObj(lhs ast.Expr, info *types.Info) types.Object {
	for lhs != nil {
		switch e := lhs.(type) {
		case *ast.ParenExpr:
			lhs = e.X
		case *ast.Ident:
			if e.Name == "_" {
				return nil
			}
			return info.ObjectOf(e)
		case *ast.SelectorExpr:
			lhs = e.X
		case *ast.IndexExpr:
			lhs = e.X
		case *ast.StarExpr:
			lhs = e.X
		default:
			return nil
		}
	}
	return nil
}

func isPureScalarType(t types.Type) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	if named, ok := t.(*types.Named); ok {
		t = named.Underlying()
	}
	basic, ok := t.(*types.Basic)
	if !ok {
		return false
	}
	if basic.Kind() == types.Uintptr || basic.Kind() == types.UnsafePointer {
		return false
	}
	return basic.Info()&(types.IsBoolean|types.IsInteger|types.IsFloat|types.IsComplex|types.IsString) != 0
}

func isTaskArgExpr(expr ast.Expr, info *types.Info) bool {
	t := info.TypeOf(expr)
	if t == nil {
		return false
	}
	if isUsageRecordTaskType(t) {
		return true
	}
	_, isSig := types.Unalias(t).Underlying().(*types.Signature)
	return isSig
}

func unwrapExpr(expr ast.Expr, info *types.Info) ast.Expr {
	for expr != nil {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.TypeAssertExpr:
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
			"context":                  ctxPkg,
			"net/http":                 httpPkg,
			"github.com/gin-gonic/gin": ginPkg,
			"github.com/Wei-Shaw/sub2api/internal/service": svcPkg,
		},
	}
}
