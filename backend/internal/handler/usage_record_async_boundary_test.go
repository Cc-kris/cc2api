package handler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Gin contexts, response writers, and pooled/mutable HTTP requests belong to
// their request. Enforce the async boundary across all usage entry points,
// including rarely exercised provider and auxiliary routes.
func TestUsageRecordTasksDoNotCaptureGinContext(t *testing.T) {
	_, filename, _, ok := runtime.Caller(0)
	require.True(t, ok)
	paths, err := filepath.Glob(filepath.Join(filepath.Dir(filename), "*.go"))
	require.NoError(t, err)
	files := token.NewFileSet()
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			forbidden := collectForbiddenAsyncCaptureNames(function.Type)
			if len(forbidden) == 0 {
				continue
			}
			localFuncLits := collectLocalFuncLits(function.Body)
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if !isAsyncUsageSubmissionCall(call.Fun) {
					return true
				}
				for _, arg := range call.Args {
					switch v := arg.(type) {
					case *ast.FuncLit:
						checkFuncLitNoForbiddenCapture(t, files, v, forbidden)
					case *ast.Ident:
						for _, lit := range localFuncLits[v.Name] {
							checkFuncLitNoForbiddenCapture(t, files, lit, forbidden)
						}
					}
				}
				return true
			})
		}
	}
}

func collectForbiddenAsyncCaptureNames(ft *ast.FuncType) map[string]string {
	if ft == nil || ft.Params == nil {
		return nil
	}
	forbidden := make(map[string]string)
	for _, param := range ft.Params.List {
		kind := forbiddenAsyncParamType(param.Type)
		if kind == "" {
			continue
		}
		for _, name := range param.Names {
			if name.Name != "" && name.Name != "_" {
				forbidden[name.Name] = kind
			}
		}
	}
	return forbidden
}

func forbiddenAsyncParamType(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		sel, ok := t.X.(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok {
			return ""
		}
		if pkg.Name == "gin" && sel.Sel.Name == "Context" {
			return "*gin.Context"
		}
		if pkg.Name == "http" && sel.Sel.Name == "Request" {
			return "*http.Request"
		}
	case *ast.SelectorExpr:
		pkg, ok := t.X.(*ast.Ident)
		if !ok {
			return ""
		}
		if (pkg.Name == "gin" || pkg.Name == "http") && t.Sel.Name == "ResponseWriter" {
			return pkg.Name + ".ResponseWriter"
		}
	}
	return ""
}

func collectLocalFuncLits(body *ast.BlockStmt) map[string][]*ast.FuncLit {
	lits := make(map[string][]*ast.FuncLit)
	ast.Inspect(body, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			return true
		}
		for i := range assign.Lhs {
			lhs, ok := assign.Lhs[i].(*ast.Ident)
			if !ok {
				continue
			}
			rhs, ok := assign.Rhs[i].(*ast.FuncLit)
			if !ok {
				continue
			}
			lits[lhs.Name] = append(lits[lhs.Name], rhs)
		}
		return true
	})
	return lits
}

func isAsyncUsageSubmissionCall(fun ast.Expr) bool {
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		switch f.Sel.Name {
		case "submitUsageRecordTask", "submitMandatoryUsageRecordTask", "submitOpenAIUsageRecordTask":
			return true
		case "Submit":
			// Match h.usageRecordWorkerPool.Submit(...)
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

func checkFuncLitNoForbiddenCapture(t *testing.T, files *token.FileSet, task *ast.FuncLit, forbidden map[string]string) {
	t.Helper()
	if task == nil || task.Body == nil {
		return
	}
	shadowed := make(map[string]bool)
	if task.Type != nil && task.Type.Params != nil {
		for _, param := range task.Type.Params.List {
			for _, name := range param.Names {
				shadowed[name.Name] = true
			}
		}
	}
	ast.Inspect(task.Body, func(node ast.Node) bool {
		// Ignore field selectors like x.c so only variable references are checked.
		if sel, ok := node.(*ast.SelectorExpr); ok {
			ast.Inspect(sel.X, func(inner ast.Node) bool {
				if name, ok := inner.(*ast.Ident); ok && !shadowed[name.Name] {
					if kind, banned := forbidden[name.Name]; banned {
						t.Errorf("%s: usage task captures %s %q; snapshot required fields before submitting", files.Position(name.Pos()), kind, name.Name)
					}
				}
				return true
			})
			return false
		}
		if name, ok := node.(*ast.Ident); ok && !shadowed[name.Name] {
			if kind, banned := forbidden[name.Name]; banned {
				t.Errorf("%s: usage task captures %s %q; snapshot required fields before submitting", files.Position(name.Pos()), kind, name.Name)
			}
		}
		return true
	})
}
