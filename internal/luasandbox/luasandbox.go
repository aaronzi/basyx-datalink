// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

// Package luasandbox runs the transformation of a mapping, aimc_main, in a
// sandboxed gopher-lua (Lua 5.1) state with a time limit.
package luasandbox

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	lua "github.com/yuin/gopher-lua"
	"github.com/yuin/gopher-lua/parse"
)

// Limits bound one evaluation.
type Limits struct {
	Timeout         time.Duration
	CallStackSize   int
	RegistryMaxSize int
}

// maxRep bounds string.rep, which would otherwise allocate any size in one
// call that the time limit can not interrupt.
const maxRep = 1 << 20

// removed are the functions of the base library that reach outside the
// sandbox or are not needed: the list of Studio's test worker plus the 5.1
// names.
var removed = []string{
	"dofile", "loadfile", "load", "loadstring", "require", "module",
	"collectgarbage", "print", "_printregs", "getfenv", "setfenv", "newproxy",
}

// Script is a compiled transformation.
type Script struct {
	proto  *lua.FunctionProto
	limits Limits
}

// Compile parses and compiles the Lua source once.
func Compile(source string, limits Limits) (*Script, error) {
	chunk, err := parse.Parse(strings.NewReader(source), "Transformation")
	if err != nil {
		return nil, fmt.Errorf("lua syntax: %w", err)
	}
	proto, err := lua.Compile(chunk, "Transformation")
	if err != nil {
		return nil, fmt.Errorf("lua: %w", err)
	}
	return &Script{proto: proto, limits: limits}, nil
}

// Run calls aimc_main with the sources, keyed by SourceId, in a fresh state
// and gives its result, keyed by SinkId. Values are float64, bool, string,
// []any and map[string]any.
func (s *Script) Run(ctx context.Context, sources map[string]any) (map[string]any, error) {
	L := lua.NewState(lua.Options{
		SkipOpenLibs:    true,
		CallStackSize:   s.limits.CallStackSize,
		RegistrySize:    min(1024, s.limits.RegistryMaxSize),
		RegistryMaxSize: s.limits.RegistryMaxSize,
	})
	defer L.Close()
	ctx, cancel := context.WithTimeout(ctx, s.limits.Timeout)
	defer cancel()
	L.SetContext(ctx)

	for _, lib := range []struct {
		name string
		open lua.LGFunction
	}{{lua.BaseLibName, lua.OpenBase}, {lua.TabLibName, lua.OpenTable}, {lua.StringLibName, lua.OpenString}, {lua.MathLibName, lua.OpenMath}} {
		if err := L.CallByParam(lua.P{Fn: L.NewFunction(lib.open), NRet: 0, Protect: true}, lua.LString(lib.name)); err != nil {
			return nil, err
		}
	}
	for _, name := range removed {
		L.SetGlobal(name, lua.LNil)
	}
	if str, ok := L.GetGlobal("string").(*lua.LTable); ok {
		str.RawSetString("rep", L.NewFunction(func(L *lua.LState) int {
			text, n := L.CheckString(1), L.CheckInt(2)
			if n > 0 && int64(len(text))*int64(n) > maxRep {
				L.RaiseError("string.rep: result longer than %d bytes", maxRep)
			}
			L.Push(lua.LString(strings.Repeat(text, max(n, 0))))
			return 1
		}))
	}

	if err := L.CallByParam(lua.P{Fn: L.NewFunctionFromProto(s.proto), NRet: 0, Protect: true}); err != nil {
		return nil, wrap(ctx, err)
	}
	main, ok := L.GetGlobal("aimc_main").(*lua.LFunction)
	if !ok {
		return nil, errors.New("the transformation defines no function aimc_main")
	}
	arg, err := toLua(L, sources)
	if err != nil {
		return nil, err
	}
	if err := L.CallByParam(lua.P{Fn: main, NRet: 1, Protect: true}, arg); err != nil {
		return nil, wrap(ctx, err)
	}
	table, ok := L.Get(-1).(*lua.LTable)
	if !ok {
		return nil, fmt.Errorf("aimc_main returned %s, not a table", L.Get(-1).Type())
	}
	result := map[string]any{}
	var bad error
	table.ForEach(func(k, v lua.LValue) {
		key, ok := k.(lua.LString)
		if !ok {
			bad = fmt.Errorf("aimc_main returned a key %s that is not a string", k.String())
			return
		}
		value, err := fromLua(v, 0)
		if err != nil {
			bad = fmt.Errorf("%s: %w", key, err)
			return
		}
		result[string(key)] = value
	})
	return result, bad
}

func wrap(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("lua: %w", ctx.Err())
	}
	return fmt.Errorf("lua: %w", err)
}

func toLua(L *lua.LState, v any) (lua.LValue, error) {
	switch v := v.(type) {
	case nil:
		return lua.LNil, nil
	case float64:
		return lua.LNumber(v), nil
	case bool:
		return lua.LBool(v), nil
	case string:
		return lua.LString(v), nil
	case []any:
		t := L.NewTable()
		for _, e := range v {
			lv, err := toLua(L, e)
			if err != nil {
				return nil, err
			}
			t.Append(lv)
		}
		return t, nil
	case map[string]any:
		t := L.NewTable()
		for k, e := range v {
			lv, err := toLua(L, e)
			if err != nil {
				return nil, err
			}
			t.RawSetString(k, lv)
		}
		return t, nil
	}
	return nil, fmt.Errorf("value of type %T can not be passed to Lua", v)
}

func fromLua(v lua.LValue, depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("result nested too deeply")
	}
	switch v := v.(type) {
	case lua.LNumber:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("%v is not a finite number", f)
		}
		return f, nil
	case lua.LBool:
		return bool(v), nil
	case lua.LString:
		return string(v), nil
	case *lua.LTable:
		if n := v.MaxN(); n > 0 {
			list := make([]any, 0, n)
			for i := 1; i <= n; i++ {
				e, err := fromLua(v.RawGetInt(i), depth+1)
				if err != nil {
					return nil, err
				}
				list = append(list, e)
			}
			return list, nil
		}
		m := map[string]any{}
		var bad error
		v.ForEach(func(k, e lua.LValue) {
			value, err := fromLua(e, depth+1)
			if err != nil {
				bad = err
			}
			m[k.String()] = value
		})
		return m, bad
	}
	return nil, fmt.Errorf("a %s can not be written", v.Type())
}
