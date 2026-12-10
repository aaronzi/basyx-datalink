// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package luasandbox

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	lua "github.com/yuin/gopher-lua"

	"github.com/eclipse-basyx/basyx-datalink/internal/luasandbox/pm"
)

// bound replaces the library functions whose work the time limit can not
// interrupt with checked ones, and writes numbers as Lua 5.1 does wherever
// a library function turns them into strings.
func bound(L *lua.LState) {
	str, ok := L.GetGlobal("string").(*lua.LTable)
	if !ok {
		return
	}
	str.RawSetString("rep", L.NewFunction(func(L *lua.LState) int {
		text, n := checkString(L, 1), L.CheckInt(2)
		if len(text) > 0 && n > maxRep/len(text) { // no overflow, unlike len*n
			L.RaiseError("string.rep: result longer than %d bytes", maxRep)
		}
		L.Push(lua.LString(strings.Repeat(text, max(n, 0))))
		return 1
	}))
	str.RawSetString("format", L.NewFunction(format))
	// The other functions take numbers as strings, written as Lua 5.1 does.
	for _, name := range []string{"byte", "len", "lower", "reverse", "sub", "upper"} {
		if original, ok := str.RawGetString(name).(*lua.LFunction); ok {
			str.RawSetString(name, L.NewFunction(func(L *lua.LState) int {
				if n, ok := L.Get(1).(lua.LNumber); ok {
					L.Replace(1, lua.LString(numberString(n)))
				}
				return original.GFunction(L)
			}))
		}
	}
	if table, ok := L.GetGlobal("table").(*lua.LTable); ok {
		table.RawSetString("concat", L.NewFunction(concat))
		table.RawSetString("sort", L.NewFunction(sortTable))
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

// luaString gives a string or a number as a string, the number written as
// Lua 5.1 does.
func luaString(v lua.LValue) (string, bool) {
	switch v := v.(type) {
	case lua.LString:
		return string(v), true
	case lua.LNumber:
		return numberString(v), true
	}
	return "", false
}

// checkString is L.CheckString, but writes a number as Lua 5.1 does.
func checkString(L *lua.LState, n int) string {
	if s, ok := luaString(L.Get(n)); ok {
		return s
	}
	return L.CheckString(n)
}

// checkTime raises an error once the evaluation is past its time limit.
// The VM checks it only between Lua instructions, not in a library call
// that calls a Go function many times, such as table.sort(t, string.find).
func checkTime(L *lua.LState) {
	if ctx := L.Context(); ctx != nil && ctx.Err() != nil {
		L.RaiseError("%v", ctx.Err())
	}
}

// compile checks and compiles a pattern.
func compile(L *lua.LState, name, pattern string) *pm.Pattern {
	if err := checkPattern(pattern); err != nil {
		L.RaiseError("string.%s: %v", name, err)
	}
	p, err := pm.Compile(pattern)
	if err != nil {
		L.RaiseError("string.%s: %v", name, err)
	}
	return p
}

// findAll runs the pattern with the step limit, which also ends at the time
// limit.
func findAll(L *lua.LState, name string, p *pm.Pattern, subject string, offset, limit int) []*pm.MatchData {
	checkTime(L)
	var done <-chan struct{}
	if ctx := L.Context(); ctx != nil {
		done = ctx.Done()
	}
	matches, err := p.Find([]byte(subject), offset, limit, &pm.Budget{Steps: maxMatchSteps, Done: done})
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
	checkTime(L)
	subject, pattern := checkString(L, 1), checkString(L, 2)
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
	matches := findAll(L, "find", compile(L, "find", pattern), subject, init, 1)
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
	subject, pattern := checkString(L, 1), checkString(L, 2)
	init := start(L, subject, 3)
	if init > len(subject) {
		L.Push(lua.LNil)
		return 1
	}
	matches := findAll(L, "match", compile(L, "match", pattern), subject, init, 1)
	if len(matches) == 0 {
		L.Push(lua.LNil)
		return 1
	}
	return pushCaptures(L, subject, matches[0])
}

// gmatch finds one match per call of the iterator, as Lua 5.1 does, where
// ^ is not an anchor.
func gmatch(L *lua.LState) int {
	subject, pattern := checkString(L, 1), checkString(L, 2)
	if strings.HasPrefix(pattern, "^") {
		pattern = "%" + pattern
	}
	p := compile(L, "gmatch", pattern)
	next := 0
	L.Push(L.NewFunction(func(L *lua.LState) int {
		if next > len(subject) {
			return 0
		}
		matches := findAll(L, "gmatch", p, subject, next, 1)
		if len(matches) == 0 {
			next = len(subject) + 1
			return 0
		}
		m := matches[0]
		next = m.Capture(1)
		if next == m.Capture(0) {
			next++ // an empty match
		}
		return pushCaptures(L, subject, m)
	}))
	return 1
}

// gsub is string.gsub with Lua 5.1's rules, built in linear time and
// refused once the result is longer than maxRep. gopher-lua's own copies
// the whole string for every match.
func gsub(L *lua.LState) int {
	subject, pattern := checkString(L, 1), checkString(L, 2)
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
	matches := findAll(L, "gsub", compile(L, "gsub", pattern), subject, 0, limit)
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
		checkTime(L) // a Go function as the replacement runs without the VM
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
					text, _ := luaString(capture(m, int(r[i]-'0')))
					part.WriteString(text)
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
		if text, ok := luaString(v); ok {
			add(text)
		} else if lua.LVAsBool(v) {
			L.RaiseError("string.gsub: invalid replacement value (a %s)", v.Type())
		} else {
			add(subject[start:end]) // nil or false keeps the match
		}
	}
	add(subject[last:])
	L.Push(lua.LString(b.String()))
	L.Push(lua.LNumber(len(matches)))
	return 2
}

// format is string.format as Lua 5.1 has it. gopher-lua hands the format
// to Go's fmt, which also accepts argument indexes, * and verbs such as %v,
// pads to a million characters per directive, and formats strings given
// for numbers, or %g, differently from C.
func format(L *lua.LState) int {
	f := checkString(L, 1)
	var b strings.Builder
	arg := 1
	for i := 0; i < len(f); i++ {
		if f[i] != '%' {
			b.WriteByte(f[i])
			continue
		}
		if i++; i < len(f) && f[i] == '%' {
			b.WriteByte('%')
			continue
		}
		checkTime(L) // %s calls __tostring, which can be a Go function
		spec := i
		for i < len(f) && strings.IndexByte("-+ #0", f[i]) >= 0 {
			i++
		}
		if i-spec > 5 {
			L.RaiseError("string.format: invalid format (repeated flags)")
		}
		flags := f[spec:i]
		width, precision := digits(L, f, &i, "width"), -1
		if i < len(f) && f[i] == '.' {
			i++
			precision = max(digits(L, f, &i, "precision"), 0)
		}
		if i == len(f) || strings.IndexByte("cdiouxXeEfgGqs", f[i]) < 0 {
			L.RaiseError("string.format: invalid option in format %q", f)
		}
		arg++
		if arg > L.GetTop() {
			L.RaiseError("string.format: bad argument #%d (no value)", arg)
		}
		// Go's fmt pads numbers as C does; strings are padded here, since
		// Go counts characters and C bytes.
		verb := func(flags string, c byte) string {
			v := "%" + flags
			if width >= 0 {
				v += strconv.Itoa(width)
			}
			if precision >= 0 {
				v += "." + strconv.Itoa(precision)
			}
			return v + string(c)
		}
		var text string
		switch c := f[i]; c {
		case 'c':
			text = pad(string([]byte{byte(integer(L, arg, false))}), flags, width)
		case 'd', 'i':
			text = fmt.Sprintf(verb(flags, 'd'), integer(L, arg, false))
		case 'o', 'u', 'x', 'X':
			n := uint64(integer(L, arg, true))
			// C ignores the sign flags of unsigned numbers and writes 0 without 0x.
			flags = strings.NewReplacer("+", "", " ", "").Replace(flags)
			if n == 0 {
				flags = strings.ReplaceAll(flags, "#", "")
			}
			if c == 'u' {
				c = 'd'
			}
			// Go's zero padding leaves the 0x out of the width; C counts it.
			if (c == 'x' || c == 'X') && strings.Contains(flags, "#") && strings.Contains(flags, "0") &&
				!strings.Contains(flags, "-") && precision < 0 && width > 2 {
				width -= 2
			}
			text = fmt.Sprintf(verb(flags, c), n)
		case 'e', 'E', 'f', 'g', 'G':
			n := float64(L.CheckNumber(arg))
			if math.IsNaN(n) || math.IsInf(n, 0) {
				s := numberString(lua.LNumber(n))
				if s[0] != '-' && strings.Contains(flags, "+") {
					s = "+" + s
				} else if s[0] != '-' && strings.Contains(flags, " ") {
					s = " " + s
				}
				if c == 'E' || c == 'G' {
					s = strings.ToUpper(s)
				}
				text = pad(s, flags, width)
				break
			}
			if precision < 0 {
				precision = 6 // C's default; Go's %g writes the shortest form
			}
			text = fmt.Sprintf(verb(flags, c), n)
		case 'q':
			text = quote(checkString(L, arg))
		case 's':
			s, ok := luaString(L.Get(arg))
			if !ok {
				s = L.ToStringMeta(L.Get(arg)).String()
			}
			if precision >= 0 && precision < len(s) {
				s = s[:precision]
			}
			text = pad(s, flags, width)
		}
		b.WriteString(text)
		if b.Len() > maxRep {
			L.RaiseError("string.format: result longer than %d bytes", maxRep)
		}
	}
	L.Push(lua.LString(b.String()))
	return 1
}

// integer gives argument arg of an integer directive, its fraction cut off
// as Lua 5.1 does. A number without an integer value is an error, as in Lua
// 5.4: Go's conversion of NaN, infinities and numbers out of range depends
// on the CPU. unsigned also accepts [2^63, 2^64), which C writes unsigned.
func integer(L *lua.LState, arg int, unsigned bool) int64 {
	n := math.Trunc(float64(L.CheckNumber(arg)))
	switch {
	case n >= -(1<<63) && n < 1<<63:
		return int64(n)
	case unsigned && n >= 1<<63 && n < 1<<64:
		return int64(uint64(n))
	}
	L.RaiseError("string.format: bad argument #%d (number has no integer representation)", arg)
	return 0
}

// digits reads up to two digits of a width or precision, or gives -1.
func digits(L *lua.LState, f string, i *int, part string) int {
	from := *i
	for *i < len(f) && f[*i] >= '0' && f[*i] <= '9' {
		*i++
	}
	if *i-from > 2 {
		L.RaiseError("string.format: invalid format (%s too long)", part)
	}
	if *i == from {
		return -1
	}
	n, _ := strconv.Atoi(f[from:*i])
	return n
}

// pad pads s with spaces to width bytes, on the right with the - flag.
func pad(s, flags string, width int) string {
	if len(s) >= width {
		return s
	}
	if strings.Contains(flags, "-") {
		return s + strings.Repeat(" ", width-len(s))
	}
	return strings.Repeat(" ", width-len(s)) + s
}

// quote is %q of Lua 5.1.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '"', '\\', '\n':
			b.WriteByte('\\')
			b.WriteByte(c)
		case '\r':
			b.WriteString("\\r")
		case 0:
			b.WriteString("\\000")
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// concat is table.concat with numbers written as Lua 5.1 does and the result
// bounded like string.rep.
func concat(L *lua.LState) int {
	t := L.CheckTable(1)
	sep := ""
	if L.Get(2) != lua.LNil {
		sep = checkString(L, 2)
	}
	from, to := L.OptInt(3, 1), L.OptInt(4, t.Len())
	var b strings.Builder
	for i := from; i <= to; i++ {
		s, ok := luaString(t.RawGetInt(i))
		if !ok {
			L.RaiseError("table.concat: invalid value (at index %d) in table for 'concat'", i)
		}
		if i > from {
			s = sep + s
		}
		if b.Len()+len(s) > maxRep {
			L.RaiseError("table.concat: result longer than %d bytes", maxRep)
		}
		b.WriteString(s)
	}
	L.Push(lua.LString(b.String()))
	return 1
}

// sortTable is table.sort with the time limit checked per comparison: a Go
// function as the comparator, such as string.find, runs without the VM.
func sortTable(L *lua.LState) int {
	t := L.CheckTable(1)
	less := L.OptFunction(2, nil)
	values := make([]lua.LValue, t.Len())
	for i := range values {
		values[i] = t.RawGetInt(i + 1)
	}
	sort.Slice(values, func(i, j int) bool {
		checkTime(L)
		if less == nil {
			return L.LessThan(values[i], values[j])
		}
		L.Push(less)
		L.Push(values[i])
		L.Push(values[j])
		L.Call(2, 1)
		ok := lua.LVAsBool(L.Get(-1))
		L.Pop(1)
		return ok
	})
	for i, v := range values {
		t.RawSetInt(i+1, v)
	}
	return 0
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
			if i++; i == len(pattern) {
				return fmt.Errorf("malformed pattern (ends with '%%')")
			}
			if pattern[i] == 'f' {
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
