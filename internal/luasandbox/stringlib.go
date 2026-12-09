// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package luasandbox

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	lua "github.com/yuin/gopher-lua"

	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox/pm"
)

// bound replaces the functions of the string library whose work the time
// limit can not interrupt with checked ones, and tostring with Lua's way of
// writing numbers.
func bound(L *lua.LState) {
	str, ok := L.GetGlobal("string").(*lua.LTable)
	if !ok {
		return
	}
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
			isString, err := checkFormat(L.CheckString(1))
			if err == nil && L.GetTop()-1 < len(isString) {
				err = fmt.Errorf("bad argument #%d (no value)", L.GetTop()+1)
			}
			if err != nil {
				L.RaiseError("string.format: %v", err)
			}
			for i, s := range isString {
				if n, ok := L.Get(i + 2).(lua.LNumber); ok && s {
					L.Replace(i+2, lua.LString(numberString(n)))
				}
			}
			return original.GFunction(L)
		}))
	}
	str.RawSetString("find", L.NewFunction(find))
	str.RawSetString("match", L.NewFunction(match))
	str.RawSetString("gmatch", L.NewFunction(gmatch))
	str.RawSetString("gfind", L.NewFunction(gmatch))
	str.RawSetString("gsub", L.NewFunction(gsub))
	if original, ok := L.GetGlobal("tostring").(*lua.LFunction); ok {
		L.SetGlobal("tostring", L.NewFunction(func(L *lua.LState) int {
			if n, ok := L.Get(1).(lua.LNumber); ok {
				L.Push(lua.LString(numberString(n)))
				return 1
			}
			return original.GFunction(L)
		}))
	}
}

// numberString writes a number as Lua 5.1 does, with %.14g, so that
// 0.1 + 0.2 is "0.3". gopher-lua writes all digits.
func numberString(n lua.LNumber) string {
	f := float64(n)
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	return strconv.FormatFloat(f, 'g', 14, 64)
}

// findAll runs the pattern with the step and capture limits.
func findAll(L *lua.LState, name, subject, pattern string, offset, limit int) []*pm.MatchData {
	if err := checkPattern(pattern); err != nil {
		L.RaiseError("string.%s: %v", name, err)
	}
	matches, err := pm.Find(pattern, []byte(subject), offset, limit, maxMatchSteps)
	if err != nil {
		L.RaiseError("string.%s: %v", name, err)
	}
	return matches
}

// pushCaptures pushes the captures of the match, or the whole match if the
// pattern has none, and gives their number.
func pushCaptures(L *lua.LState, subject string, m *pm.MatchData) int {
	if m.CaptureLength() == 2 {
		L.Push(lua.LString(subject[m.Capture(0):m.Capture(1)]))
		return 1
	}
	for i := 2; i < m.CaptureLength(); i += 2 {
		if m.IsPosCapture(i) {
			L.Push(lua.LNumber(m.Capture(i)))
		} else {
			L.Push(lua.LString(subject[m.Capture(i):m.Capture(i+1)]))
		}
	}
	return m.CaptureLength()/2 - 1
}

// start gives the 0-based offset of a 1-based init argument, as Lua 5.1.
func start(L *lua.LState, subject string, arg int) int {
	i := L.OptInt(arg, 1)
	if i < 0 {
		i = max(len(subject)+i+1, 1)
	}
	return max(i, 1) - 1
}

func find(L *lua.LState) int {
	subject, pattern := L.CheckString(1), L.CheckString(2)
	init := start(L, subject, 3)
	if init > len(subject) {
		L.Push(lua.LNil)
		return 1
	}
	if lua.LVAsBool(L.Get(4)) || !strings.ContainsAny(pattern, "^$*+?.([%-") {
		pos := strings.Index(subject[init:], pattern)
		if pos < 0 {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(lua.LNumber(init + pos + 1))
		L.Push(lua.LNumber(init + pos + len(pattern)))
		return 2
	}
	matches := findAll(L, "find", subject, pattern, init, 1)
	if len(matches) == 0 {
		L.Push(lua.LNil)
		return 1
	}
	m := matches[0]
	L.Push(lua.LNumber(m.Capture(0) + 1))
	L.Push(lua.LNumber(m.Capture(1)))
	if m.CaptureLength() == 2 {
		return 2
	}
	return 2 + pushCaptures(L, subject, m)
}

func match(L *lua.LState) int {
	subject, pattern := L.CheckString(1), L.CheckString(2)
	init := start(L, subject, 3)
	if init > len(subject) {
		L.Push(lua.LNil)
		return 1
	}
	matches := findAll(L, "match", subject, pattern, init, 1)
	if len(matches) == 0 {
		L.Push(lua.LNil)
		return 1
	}
	return pushCaptures(L, subject, matches[0])
}

func gmatch(L *lua.LState) int {
	subject, pattern := L.CheckString(1), L.CheckString(2)
	matches := findAll(L, "gmatch", subject, pattern, 0, -1)
	next := 0
	L.Push(L.NewFunction(func(L *lua.LState) int {
		if next == len(matches) {
			return 0
		}
		next++
		return pushCaptures(L, subject, matches[next-1])
	}))
	return 1
}

// gsub is string.gsub with Lua 5.1's rules, built in linear time and
// refused once the result is longer than maxRep. gopher-lua's own copies
// the whole string for every match.
func gsub(L *lua.LState) int {
	subject, pattern := L.CheckString(1), L.CheckString(2)
	L.CheckTypes(3, lua.LTString, lua.LTNumber, lua.LTTable, lua.LTFunction)
	repl := L.Get(3)
	if n, ok := repl.(lua.LNumber); ok {
		repl = lua.LString(numberString(n))
	}
	limit := len(subject) + 1
	if L.Get(4) != lua.LNil {
		n := float64(L.CheckNumber(4))
		if !(n >= 1) { // also NaN
			L.Push(lua.LString(subject))
			L.Push(lua.LNumber(0))
			return 2
		}
		limit = int(min(n, float64(limit)))
	}
	matches := findAll(L, "gsub", subject, pattern, 0, limit)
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
	toString := func(v lua.LValue) string {
		if n, ok := v.(lua.LNumber); ok {
			return numberString(n)
		}
		return v.String()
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
					part.WriteString(toString(capture(m, int(r[i]-'0'))))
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
			add(toString(v))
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

// checkFormat accepts the directives of Lua 5.1's string.format and gives,
// per argument, whether its directive is %s. gopher-lua hands the format to
// Go's fmt, which also accepts argument indexes, * and verbs such as %v,
// and pads to a million characters per directive.
func checkFormat(format string) (isString []bool, err error) {
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		if i++; i < len(format) && format[i] == '%' {
			continue
		}
		flags := 0
		for i < len(format) && strings.IndexByte("-+ #0", format[i]) >= 0 {
			i++
			flags++
		}
		if flags > 5 {
			return nil, fmt.Errorf("invalid format (repeated flags)")
		}
		for _, part := range []string{"width", "precision"} {
			digits := 0
			for i < len(format) && format[i] >= '0' && format[i] <= '9' {
				i++
				digits++
			}
			if digits > 2 {
				return nil, fmt.Errorf("invalid format (%s too long)", part)
			}
			if part == "width" && i < len(format) && format[i] == '.' {
				i++
			} else {
				break
			}
		}
		if i == len(format) || strings.IndexByte("cdiouxXeEfgGqs", format[i]) < 0 {
			return nil, fmt.Errorf("invalid option in format %q", format)
		}
		isString = append(isString, format[i] == 's')
	}
	return isString, nil
}

// checkPattern refuses patterns that gopher-lua parses by recursion too deep
// for the Go stack, and %f: gopher-lua has no frontier pattern and reads it
// as the letter f.
func checkPattern(pattern string) error {
	if len(pattern) > maxPattern {
		return fmt.Errorf("pattern longer than %d bytes", maxPattern)
	}
	captures := 0
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '%':
			if i++; i < len(pattern) && pattern[i] == 'f' {
				return fmt.Errorf("frontier patterns (%%f) are not supported")
			}
		case '[':
			i = skipSet(pattern, i)
		case '(':
			captures++
		}
	}
	if captures > maxCaptures {
		return fmt.Errorf("pattern has more than %d captures", maxCaptures)
	}
	return nil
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
