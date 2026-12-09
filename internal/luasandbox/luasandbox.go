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
	"github.com/yuin/gopher-lua/pm"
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
	if original, ok := str.RawGetString("format").(*lua.LFunction); ok {
		str.RawSetString("format", L.NewFunction(func(L *lua.LState) int {
			if err := checkFormat(L.CheckString(1)); err != nil {
				L.RaiseError("string.format: %v", err)
			}
			return original.GFunction(L)
		}))
	}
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
			if !plain {
				if err := checkPattern(pattern, len(subject)); err != nil {
					L.RaiseError("string.%s: %v", name, err)
				}
			}
			if name == "gsub" {
				return gsub(L, subject, pattern)
			}
			return original.GFunction(L)
		}, upvalues...))
	}
}

// gsub is string.gsub with Lua 5.1's replacement rules, built in linear
// time and refused once the result is longer than maxRep. gopher-lua's own
// copies the whole string for every match.
func gsub(L *lua.LState, subject, pattern string) int {
	L.CheckTypes(3, lua.LTString, lua.LTTable, lua.LTFunction)
	repl := L.Get(3)
	limit := -1 // as in gopher-lua: no limit
	if n, ok := L.Get(4).(lua.LNumber); ok && n >= 0 && n < math.MaxInt32 {
		limit = int(n)
	}
	matches, err := pm.Find(pattern, []byte(subject), 0, limit)
	if err != nil {
		L.RaiseError("string.gsub: %v", err)
	}
	var b strings.Builder
	add := func(s string) {
		if b.Len()+len(s) > maxRep {
			L.RaiseError("string.gsub: result longer than %d bytes", maxRep)
		}
		b.WriteString(s)
	}
	// capture gives capture i (1-based) as a value; capture 0, or 1 without
	// captures, is the whole match.
	capture := func(m *pm.MatchData, i int) lua.LValue {
		if i == 1 && m.CaptureLength() == 2 {
			i = 0
		}
		if 2*i >= m.CaptureLength() {
			L.RaiseError("string.gsub: invalid capture index %%%d", i)
		}
		if m.IsPosCapture(2 * i) {
			return lua.LNumber(m.Capture(2 * i))
		}
		return lua.LString(subject[m.Capture(2*i):m.Capture(2*i+1)])
	}
	last := 0
	for _, m := range matches {
		start, end := m.Capture(0), m.Capture(1)
		add(subject[last:start])
		last = end
		var v lua.LValue
		switch r := repl.(type) {
		case lua.LString:
			var part strings.Builder
			for i := 0; i < len(r); i++ {
				c := r[i]
				if c != '%' || i+1 == len(r) {
					part.WriteByte(c)
				} else if i++; r[i] >= '0' && r[i] <= '9' {
					part.WriteString(capture(m, int(r[i]-'0')).String())
				} else {
					part.WriteByte(r[i]) // %% and %x give the character
				}
				if part.Len() > maxRep {
					L.RaiseError("string.gsub: result longer than %d bytes", maxRep)
				}
			}
			add(part.String())
			continue
		case *lua.LTable:
			v = L.GetTable(r, capture(m, 1))
		case *lua.LFunction:
			n := max(1, m.CaptureLength()/2-1)
			L.Push(r)
			for i := 1; i <= n; i++ {
				L.Push(capture(m, i))
			}
			L.Call(n, 1)
			v = L.Get(-1)
			L.Pop(1)
		}
		switch v := v.(type) {
		case lua.LString, lua.LNumber:
			add(v.String())
		default:
			if lua.LVAsBool(v) {
				L.RaiseError("string.gsub: invalid replacement value (a %s)", v.Type())
			}
			add(subject[start:end]) // nil or false keeps the match
		}
	}
	add(subject[last:])
	L.Push(lua.LString(b.String()))
	L.Push(lua.LNumber(len(matches)))
	return 2
}

// checkFormat refuses widths and precisions of more than two digits, as Lua
// 5.1 does; Go's fmt pads to a million characters per directive.
func checkFormat(format string) error {
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		i++
		for i < len(format) && strings.IndexByte("-+ #0", format[i]) >= 0 {
			i++
		}
		for _, part := range []string{"width", "precision"} {
			digits := 0
			for i < len(format) && format[i] >= '0' && format[i] <= '9' {
				i++
				digits++
			}
			if digits > 2 {
				return fmt.Errorf("invalid format (%s too long)", part)
			}
			if part == "width" && i < len(format) && format[i] == '.' {
				i++
			} else {
				break
			}
		}
	}
	return nil
}

// checkPattern refuses patterns that gopher-lua parses by recursion too deep
// for the Go stack, or whose matching could take more than maxMatchSteps.
func checkPattern(pattern string, n int) error {
	if len(pattern) > maxPattern {
		return fmt.Errorf("pattern longer than %d bytes", maxPattern)
	}
	steps, captures := matchSteps(pattern, n)
	if captures > maxCaptures {
		return fmt.Errorf("pattern has more than %d captures", maxCaptures)
	}
	if steps > maxMatchSteps {
		return fmt.Errorf("pattern %q is too costly for a string of %d bytes", pattern, n)
	}
	return nil
}

// matchSteps is an upper bound on the steps of matching the pattern at every
// position of a subject of n bytes, and the number of captures. Each
// repetition (*, +, - or ? after a character class), %b and back-reference
// can backtrack or compare over the whole subject.
func matchSteps(pattern string, n int) (steps float64, captures int) {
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
		case c == '%' && i+1 < len(pattern) && pattern[i+1] >= '1' && pattern[i+1] <= '9':
			repetitions++
			i++
			class = false
		case c == '%':
			i++
			class = true
		case c == '[':
			i = skipSet(pattern, i)
			class = true
		case (c == '*' || c == '+' || c == '-' || c == '?') && class:
			repetitions++
			class = false
		case c == '(':
			captures++
			class = false
		case c == ')':
			class = false
		default:
			class = true
		}
	}
	return math.Pow(float64(n+1), float64(repetitions)), captures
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
