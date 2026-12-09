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
// string.gsub with a string replacement create in one call; maxMatchSteps
// bounds the backtracking of a pattern function.
//
// shortcut: memory is not bounded in-process (a loop of s = s .. s still
// grows), until transformations run in a separate process with limits.
const (
	maxRep        = 1 << 20
	maxMatchSteps = 1e8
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
	return &Script{proto: proto, limits: limits, busy: make(chan struct{}, 1)}, nil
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
		values, err := s.run(ctx, sources)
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
		bound(L, str)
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

// bound replaces the functions of the string library whose work the time
// limit can not interrupt with checked ones.
func bound(L *lua.LState, str *lua.LTable) {
	str.RawSetString("rep", L.NewFunction(func(L *lua.LState) int {
		text, n := L.CheckString(1), L.CheckInt(2)
		if n > 0 && int64(len(text))*int64(n) > maxRep {
			L.RaiseError("string.rep: result longer than %d bytes", maxRep)
		}
		L.Push(lua.LString(strings.Repeat(text, max(n, 0))))
		return 1
	}))
	for _, name := range []string{"find", "match", "gmatch", "gfind", "gsub"} {
		original, ok := str.RawGetString(name).(*lua.LFunction)
		if !ok {
			continue
		}
		// gmatch reads its iterator from an upvalue, so the wrapper keeps them.
		var upvalues []lua.LValue
		for _, u := range original.Upvalues {
			upvalues = append(upvalues, u.Value())
		}
		str.RawSetString(name, L.NewClosure(func(L *lua.LState) int {
			subject, pattern := L.CheckString(1), L.CheckString(2)
			plain := name == "find" && lua.LVAsBool(L.Get(4))
			if !plain && matchSteps(pattern, len(subject)) > maxMatchSteps {
				L.RaiseError("string.%s: pattern %q is too costly for a string of %d bytes", name, pattern, len(subject))
			}
			if repl, ok := L.Get(3).(lua.LString); ok && name == "gsub" {
				n := len(subject) + 1
				if limit, ok := L.Get(4).(lua.LNumber); ok {
					n = min(n, max(int(limit), 0))
				}
				refs := strings.Count(string(repl), "%")
				if int64(len(subject))+int64(n)*int64(len(repl))+int64(refs)*int64(len(subject)) > maxRep {
					L.RaiseError("string.gsub: result can be longer than %d bytes", maxRep)
				}
			}
			return original.GFunction(L)
		}, upvalues...))
	}
}

// matchSteps is an upper bound on the steps of matching the pattern at every
// position of a subject of n bytes: each unbounded repetition (*, + or - after
// a character class, and %b) can backtrack over the whole subject.
func matchSteps(pattern string, n int) float64 {
	repetitions := 1 // the start positions
	class := false   // whether a character class was just read
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case c == '%' && i+1 < len(pattern) && pattern[i+1] == 'b':
			repetitions++
			i += 3
			class = false
		case c == '%' && i+1 < len(pattern) && pattern[i+1] == 'f':
			i = skipSet(pattern, i+2)
			class = false
		case c == '%':
			i++
			class = true
		case c == '[':
			i = skipSet(pattern, i)
			class = true
		case (c == '*' || c == '+' || c == '-') && class:
			repetitions++
			class = false
		case c == '?' && class, c == '(', c == ')':
			class = false
		default:
			class = true
		}
	}
	return math.Pow(float64(n+1), float64(repetitions))
}

// skipSet gives the index of the ] that ends the set starting at i.
func skipSet(pattern string, i int) int {
	j := i + 1
	if j < len(pattern) && pattern[j] == '^' {
		j++
	}
	if j < len(pattern) && pattern[j] == ']' {
		j++
	}
	for ; j < len(pattern) && pattern[j] != ']'; j++ {
		if pattern[j] == '%' {
			j++
		}
	}
	return j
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
