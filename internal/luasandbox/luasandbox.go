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

// The time limit is checked between Lua instructions, not inside the Go
// functions of the string library. maxRep bounds what string.rep and
// string.gsub create in one call; maxMatchSteps bounds the work of one call
// of a pattern function.
//
// shortcut: memory is not bounded in-process (a loop of s = s .. s still
// grows), until transformations run in a separate process with limits.
const (
	maxRep        = 1 << 20
	maxMatchSteps = 10_000_000 // about 50 ms
	maxPattern    = 4 << 10
	maxCaptures   = 32 // LUA_MAXCAPTURES of Lua 5.1
	// maxSource bounds a transformation: gopher-lua's parser and compiler
	// recurse once per nesting level and overflow the Go stack on deep input.
	maxSource = 64 << 10
)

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
	// busy holds a token while an evaluation runs, so that one which overran
	// its time limit inside a Go function blocks the next.
	busy chan struct{}
	eval func(context.Context, map[string]any) (map[string]any, error) // run, replaced in tests
}

// Compile parses and compiles the Lua source once.
func Compile(source string, limits Limits) (*Script, error) {
	if len(source) > maxSource {
		return nil, fmt.Errorf("lua: the transformation is longer than %d bytes", maxSource)
	}
	chunk, err := parse.Parse(strings.NewReader(source), "Transformation")
	if err != nil {
		return nil, fmt.Errorf("lua syntax: %w", err)
	}
	proto, err := lua.Compile(chunk, "Transformation")
	if err != nil {
		return nil, fmt.Errorf("lua: %w", err)
	}
	s := &Script{proto: proto, limits: limits, busy: make(chan struct{}, 1)}
	s.eval = s.run
	return s, nil
}

type result struct {
	values map[string]any
	err    error
}

// Run calls aimc_main with the sources, keyed by SourceId, in a fresh state
// and gives its result, keyed by SinkId. Sources are float64, bool, string,
// []any and map[string]any; results are float64, bool and string. Run returns
// at the latest twice the time limit after it was called, even if the
// evaluation does not end; the next Run then fails until it has.
func (s *Script) Run(ctx context.Context, sources map[string]any) (map[string]any, error) {
	select {
	case s.busy <- struct{}{}:
	default:
		return nil, errors.New("lua: an earlier evaluation is still running past the time limit")
	}
	done := make(chan result, 1)
	go func() {
		values, err := s.eval(ctx, sources)
		<-s.busy
		done <- result{values, err}
	}()
	timer := time.NewTimer(2 * s.limits.Timeout)
	defer timer.Stop()
	select {
	case r := <-done:
		return r.values, r.err
	case <-ctx.Done():
		return nil, fmt.Errorf("lua: %w", ctx.Err())
	case <-timer.C:
		return nil, fmt.Errorf("lua: a library function ran past the time limit of %s", s.limits.Timeout)
	}
}

func (s *Script) run(ctx context.Context, sources map[string]any) (map[string]any, error) {
	L := lua.NewState(lua.Options{
		SkipOpenLibs:    true,
		CallStackSize:   s.limits.CallStackSize,
		RegistrySize:    min(1024, s.limits.RegistryMaxSize),
		RegistryMaxSize: s.limits.RegistryMaxSize,
		// gopher-lua grows the registry by 32 slots and copies it each time,
		// which costs quadratic time on the way to the maximum.
		RegistryGrowStep: 4096,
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
	bound(L)

	if err := L.CallByParam(lua.P{Fn: L.NewFunctionFromProto(s.proto), NRet: 0, Protect: true}); err != nil {
		// The main chunk does not see the sources, so a missing source can
		// not explain its errors: no ScriptError.
		if ctx.Err() != nil {
			return nil, fmt.Errorf("lua: %w", ctx.Err())
		}
		return nil, fmt.Errorf("lua: %w", err)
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
	values := map[string]any{}
	var bad error
	table.ForEach(func(k, v lua.LValue) {
		if bad != nil {
			return
		}
		key, ok := k.(lua.LString)
		if !ok {
			bad = fmt.Errorf("aimc_main returned a key %s that is not a string", k.String())
			return
		}
		value, err := fromLua(v)
		if err != nil {
			bad = fmt.Errorf("%s: %w", key, err)
			return
		}
		values[string(key)] = value
	})
	return values, bad
}

// ScriptError is an error the script raised, or one of a library function
// it called, as opposed to the time limit or a result DataLink refuses.
type ScriptError struct{ Err error }

func (e *ScriptError) Error() string { return "lua: " + e.Err.Error() }
func (e *ScriptError) Unwrap() error { return e.Err }

func wrap(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("lua: %w", ctx.Err())
	}
	// A Go panic is a bug in DataLink or gopher-lua, not in the script.
	if apiErr, ok := errors.AsType[*lua.ApiError](err); ok && apiErr.Type == lua.ApiErrorPanic {
		return fmt.Errorf("lua: %w", err)
	}
	return &ScriptError{err}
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
		for i, e := range v {
			lv, err := toLua(L, e)
			if err != nil {
				return nil, err
			}
			t.RawSetInt(i+1, lv) // Append would skip a nil and shift the rest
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

// fromLua converts a result. Sinks are Properties, so only scalars are
// accepted.
func fromLua(v lua.LValue) (any, error) {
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
	}
	return nil, fmt.Errorf("a %s can not be written", v.Type())
}
