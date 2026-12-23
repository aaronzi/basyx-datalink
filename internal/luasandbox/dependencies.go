// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package luasandbox

import (
	"maps"
	"slices"
	"strconv"

	"github.com/yuin/gopher-lua/ast"
)

// Recognize independent blocks by what runs, including their guards. Each
// block may write one new intermediate or result. No aliases, shared mutable
// locals, early exits or dynamic keys. Anything else needs all sources.
func dependencies(chunk []ast.Stmt) map[string][]string {
	if len(chunk) == 0 {
		return nil
	}
	main, ok := chunk[len(chunk)-1].(*ast.FuncDefStmt)
	if !ok || ident(main.Name.Func) != "aimc_main" || main.Name.Receiver != nil || len(main.Func.ParList.Names) != 1 {
		return nil
	}
	for _, stmt := range chunk[:len(chunk)-1] {
		local, ok := stmt.(*ast.LocalAssignStmt)
		if !ok || len(local.Names) != 1 {
			return nil
		}
		if local.Names[0] == "json_encode" && len(local.Exprs) == 0 {
			continue
		}
		if (local.Names[0] != "num" && local.Names[0] != "text") || len(local.Exprs) != 1 {
			return nil
		}
		fn, ok := local.Exprs[0].(*ast.FunctionExpr)
		if !ok || !slices.Equal(fn.ParList.Names, []string{"value"}) || !(&block{}).statements(fn.Stmts, false) {
			return nil
		}
	}
	body := main.Func.Stmts
	if len(body) < 2 {
		return nil
	}
	init, ok := body[0].(*ast.LocalAssignStmt)
	end, returns := body[len(body)-1].(*ast.ReturnStmt)
	if !ok || !returns || len(end.Exprs) != 1 || len(init.Names) != len(init.Exprs) || len(init.Names) < 1 || len(init.Names) > 2 {
		return nil
	}
	for _, e := range init.Exprs {
		if table, ok := e.(*ast.TableExpr); !ok || len(table.Fields) != 0 {
			return nil
		}
	}
	source, result := main.Func.ParList.Names[0], init.Names[len(init.Names)-1]
	if (source != "s" && source != "sources") || (result != "r" && result != "result") || ident(end.Exprs[0]) != result || len(init.Names) == 2 && init.Names[0] != "v" {
		return nil
	}
	nodes := map[int][]string{}
	intermediateInputs := map[string]bool{}
	outputs := map[string][]string{}
	for _, stmt := range body[1 : len(body)-1] {
		b := block{source: source, result: result, nodes: nodes, inputs: map[string]bool{}}
		switch stmt.(type) {
		case *ast.DoBlockStmt, *ast.IfStmt:
		default:
			return nil
		}
		if !b.statements([]ast.Stmt{stmt}, false) || b.target == nil {
			return nil
		}
		ids := slices.Sorted(maps.Keys(b.inputs))
		switch ident(b.target.Object) {
		case result:
			key, ok := b.target.Key.(*ast.StringExpr)
			if !ok {
				return nil
			}
			if _, duplicate := outputs[key.Value]; duplicate {
				return nil
			}
			outputs[key.Value] = ids
		case "v":
			i := index(b.target)
			if _, duplicate := nodes[i]; duplicate || i == 0 || len(init.Names) != 2 {
				return nil
			}
			nodes[i] = ids
			maps.Copy(intermediateInputs, b.inputs)
		default:
			return nil
		}
	}
	// Lua evaluates even an unused intermediate. If its source is absent
	// from every output, no output would wake the runner when it arrives.
	for _, ids := range outputs {
		for _, id := range ids {
			delete(intermediateInputs, id)
		}
	}
	if len(intermediateInputs) != 0 {
		return nil
	}
	return outputs
}

type block struct {
	source, result string // empty for pure helper functions
	nodes          map[int][]string
	inputs         map[string]bool
	target         *ast.AttrGetExpr
}

func ident(e ast.Expr) string {
	if name, ok := e.(*ast.IdentExpr); ok {
		return name.Value
	}
	return ""
}

func index(e *ast.AttrGetExpr) int {
	// gopher-lua can interpret a leading zero as octal.
	if key, ok := e.Key.(*ast.NumberExpr); ok && key.Value != "" && key.Value[0] != '0' {
		if i, err := strconv.ParseUint(key.Value, 10, 31); err == nil {
			return int(i)
		}
	}
	return 0
}

func (b *block) statements(stmts []ast.Stmt, valueLocal bool) bool {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *ast.LocalAssignStmt:
			for _, name := range s.Names {
				if !localName(name) {
					return false
				}
				if name == "value" {
					valueLocal = true
				}
			}
			if !b.expressions(s.Exprs) {
				return false
			}
		case *ast.IfStmt:
			if !b.read(s.Condition) || !b.statements(s.Then, valueLocal) || !b.statements(s.Else, valueLocal) {
				return false
			}
		case *ast.DoBlockStmt:
			if !b.statements(s.Stmts, valueLocal) {
				return false
			}
		case *ast.AssignStmt:
			if b.source == "" || len(s.Lhs) != 1 || len(s.Rhs) != 1 || !b.read(s.Rhs[0]) {
				return false
			}
			if ident(s.Lhs[0]) == "value" && valueLocal {
				continue
			}
			target, ok := s.Lhs[0].(*ast.AttrGetExpr)
			if !ok || b.target != nil {
				return false
			}
			b.target = target
		case *ast.ReturnStmt:
			if b.source != "" || !b.expressions(s.Exprs) {
				return false
			}
		case *ast.FuncCallStmt:
			if b.source != "" || !b.read(s.Expr) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (b *block) expressions(exprs []ast.Expr) bool {
	for _, e := range exprs {
		if !b.read(e) {
			return false
		}
	}
	return true
}

func localName(name string) bool {
	switch name {
	case "value", "number", "key", "mean":
		return true
	}
	if len(name) > 2 && name[:2] == "in" {
		_, err := strconv.ParseUint(name[2:], 10, 32)
		return err == nil
	}
	return false
}

func (b *block) read(e ast.Expr) bool {
	switch x := e.(type) {
	case ast.ConstExpr:
		return true
	case *ast.IdentExpr:
		return localName(x.Value) || x.Value == "json_encode"
	case *ast.AttrGetExpr:
		switch ident(x.Object) {
		case b.source:
			key, ok := x.Key.(*ast.StringExpr)
			if !ok || b.source == "" {
				return false
			}
			b.inputs[key.Value] = true
			return true
		case "v":
			ids, ok := b.nodes[index(x)]
			for _, id := range ids {
				b.inputs[id] = true
			}
			return ok
		case "math":
			key, ok := x.Key.(*ast.StringExpr)
			return ok && key.Value == "huge"
		}
	case *ast.FuncCallExpr:
		if x.Receiver != nil || !b.expressions(x.Args) {
			return false
		}
		switch ident(x.Func) {
		case "num", "text", "tonumber", "type", "tostring", "error", "json_encode":
			return true
		}
		if f, ok := x.Func.(*ast.AttrGetExpr); ok {
			if key, ok := f.Key.(*ast.StringExpr); ok {
				switch ident(f.Object) + "." + key.Value {
				case "math.floor", "math.abs", "math.min", "math.max", "string.format":
					return true
				}
			}
		}
	case *ast.ArithmeticOpExpr:
		return b.read(x.Lhs) && b.read(x.Rhs)
	case *ast.RelationalOpExpr:
		return b.read(x.Lhs) && b.read(x.Rhs)
	case *ast.LogicalOpExpr:
		return b.read(x.Lhs) && b.read(x.Rhs)
	case *ast.StringConcatOpExpr:
		return b.read(x.Lhs) && b.read(x.Rhs)
	case *ast.UnaryMinusOpExpr:
		return b.read(x.Expr)
	case *ast.UnaryNotOpExpr:
		return b.read(x.Expr)
	}
	return false
}
