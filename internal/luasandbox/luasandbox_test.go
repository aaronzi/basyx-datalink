// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package luasandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	lua "github.com/yuin/gopher-lua"
)

// The tests run in worker processes, as in DataLink, but without a memory
// limit: the race detector maps more than any. TestLuaMemoryLimit in
// cmd/datalink tests the limit.
var (
	workers = NewWorkers(2, 0, slog.New(slog.DiscardHandler))
	limits  = Limits{Timeout: 200 * time.Millisecond, CallStackSize: 256, RegistryMaxSize: 65536, Workers: workers}
)

func TestMain(m *testing.M) {
	ServeWorker()
	code := m.Run()
	workers.Close()
	os.Exit(code)
}

func run(t *testing.T, source string, sources map[string]any) (map[string]any, error) {
	t.Helper()
	script, err := Compile(source, limits)
	if err != nil {
		t.Fatal(err)
	}
	return script.Run(context.Background(), sources)
}

func TestDemoTransformation(t *testing.T) {
	// The voltage mapping of Studio's PM-200 demo.
	result, err := run(t, `
function aimc_main(sources)
  local l1, l2, l3 = sources["voltage_l1"], sources["voltage_l2"], sources["voltage_l3"]
  local average = (l1 + l2 + l3) / 3
  local deviation = math.max(math.abs(l1 - average), math.abs(l2 - average), math.abs(l3 - average))
  return {
    voltage_average = average,
    voltage_imbalance = deviation / average * 100
  }
end`, map[string]any{"voltage_l1": 230.0, "voltage_l2": 231.0, "voltage_l3": 232.0})
	if err != nil {
		t.Fatal(err)
	}
	if result["voltage_average"] != 231.0 || math.Abs(result["voltage_imbalance"].(float64)-0.4329) > 1e-3 {
		t.Fatalf("got %v", result)
	}
}

func TestTablesIn(t *testing.T) {
	result, err := run(t, `
function aimc_main(s)
  return { state = s.status.state, second = s.list[2] }
end`, map[string]any{"status": map[string]any{"state": "running"}, "list": []any{1.0, 2.0}})
	if err != nil {
		t.Fatal(err)
	}
	if result["state"] != "running" || result["second"] != 2.0 {
		t.Fatalf("got %v", result)
	}
}

func TestPatterns(t *testing.T) {
	result, err := run(t, `
function aimc_main(s)
  local y, m, d = s.date:match("(%d+)-(%d+)-(%d+)")
  local words = 0
  for _ in s.text:gmatch("%a+") do words = words + 1 end
  return { day = tonumber(d), words = words, trimmed = (s.text:gsub("%s+", " ")), at = s.text:find("b c", 1, true) }
end`, map[string]any{"date": "2026-12-09", "text": "a  b c"})
	if err != nil {
		t.Fatal(err)
	}
	if result["day"] != 9.0 || result["words"] != 3.0 || result["trimmed"] != "a b c" || result["at"] != 4.0 {
		t.Fatalf("got %v", result)
	}
}

func TestNullsKeepTheirIndex(t *testing.T) {
	result, err := run(t, `function aimc_main(s) return { third = s.x[3] } end`, map[string]any{"x": []any{1.0, nil, 3.0}})
	if err != nil || result["third"] != 3.0 {
		t.Fatalf("got %v, %v", result, err)
	}
}

func TestGsubReplacements(t *testing.T) {
	result, err := run(t, `function aimc_main(s)
  local t = s.text:gsub("%a+", { a = "A" })
  local f = s.text:gsub("(%a+)", function(w) return w:upper() end)
  return { t = t, f = f }
end`, map[string]any{"text": "a bc"})
	if err != nil || result["t"] != "A bc" || result["f"] != "A BC" {
		t.Fatalf("got %v, %v", result, err)
	}
}

func TestGsubLikeLua(t *testing.T) {
	result, err := run(t, `function aimc_main(s)
  local a, n = ("hello world"):gsub("o", "0", 1)
  local b = ("x = 1, y = 2"):gsub("(%w+) = (%w+)", "%2 = %1")
  local c = ("abc"):gsub("%w", "%0%0")
  local d = ("50%"):gsub("%%", "%% of")
  local e = ("a.b"):gsub("%.", { ["."] = false })
  local f = ("()"):gsub("()", "%1")
  local g = ("hi"):gsub("", "-")
  local h, hn = ("aaa"):gsub("a", "b", 0)
  local i = ("a,b"):gsub(",", 0)
  local j = ("aaa"):gsub("a", "b", "2")
  local k = ("x"):gsub("x", function() return 0.1 + 0.2 end)
  return { a = a, n = n, b = b, c = c, d = d, e = e, f = f, g = g, h = h, hn = hn, i = i, j = j, k = k,
    l = tostring(0.1 + 0.2), m = tostring(3), o = string.format("%s|%5.1f", 0.1 + 0.2, 2) }
end`, nil)
	want := map[string]any{"a": "hell0 world", "n": 1.0, "b": "1 = x, 2 = y", "c": "aabbcc",
		"d": "50% of", "e": "a.b", "f": "1(2)3", "g": "-h-i-", "h": "aaa", "hn": 0.0, "i": "a0b", "j": "bba",
		"k": "0.3", "l": "0.3", "m": "3", "o": "0.3|  2.0"}
	if err != nil || fmt.Sprint(result) != fmt.Sprint(want) {
		t.Fatalf("got %v, %v", result, err)
	}
	for _, src := range []string{`("a"):gsub("a", { a = {} })`, `("a"):gsub("a", "%2")`} {
		if _, err := run(t, "function aimc_main(s) local x = "+src+" return {} end", nil); err == nil {
			t.Errorf("%s: no error", src)
		}
	}
}

func TestStringWorkIsBounded(t *testing.T) {
	for name, src := range map[string]string{
		"gsub, many matches": `string.gsub(string.rep("a", 1048576), "a", "")`,
		"gsub, limit -1":     `string.gsub(string.rep("a", 1000), "", string.rep("b", 1000000), -1)`,
		"gsub, limit NaN":    `string.gsub(string.rep("a", 1000), "", string.rep("b", 1000000), 0/0)`,
		"gsub, limit 1e300":  `string.gsub(string.rep("a", 1000), "", string.rep("b", 1000000), 1e300)`,
		"gsub, function":     `string.gsub(string.rep("a", 1000), "a", function() return string.rep("b", 2000) end)`,
		"format, width":      `string.format("%999999d", 1)`,
		"format, precision":  `string.format("%.100f", 1)`,
		"format, index":      `string.format("%.[1]999999f", 1)`,
		"format, Go verb":    `string.format("%v", {})`,
		"format, missing":    `string.format("%d %d", 1)`,
		"unpack":             `unpack({}, 1, 1e5)`,
	} {
		start := time.Now()
		_, err := run(t, "function aimc_main(s) local x = "+src+" return {} end", nil)
		// A count below 1 means no replacement in Lua 5.1, so nothing to refuse.
		if err == nil && name != "gsub, many matches" && name != "gsub, limit -1" && name != "gsub, limit NaN" {
			t.Errorf("%s: no error", name)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("%s: took %v", name, d)
		}
	}
	if result, err := run(t, `function aimc_main(s) return { x = string.format("%5.2f|%-3d|%%", 1.5, 7) } end`, nil); err != nil || result["x"] != " 1.50|7  |%" {
		t.Fatalf("got %v, %v", result, err)
	}
}

func TestLongTransformation(t *testing.T) {
	source := "local x = " + strings.Repeat("{", maxSource) + strings.Repeat("}", maxSource)
	if _, err := Compile(source, limits); err == nil {
		t.Fatal("compiled")
	}
}

func TestPatternIdioms(t *testing.T) {
	// Common idioms work on long strings; the step budget counts real work.
	result, err := run(t, `function aimc_main(s)
  local text = string.rep(" ", 1000) .. string.rep("ab", 5000) .. string.rep(" ", 1000)
  local words = 0
  for w in ("one two three"):gmatch("%a+") do words = words + 1 end
  local a, b, x = ("key=42"):find("=(%d+)")
  return {
    trimmed = #text:match("^%s*(.-)%s*$"),
    date = ("2026-12-09"):gsub("(%d+)-(%d+)-(%d+)", "%3.%2.%1"),
    words = words, a = a, b = b, x = x,
    plain = ("a.b"):find(".", 1, true),
    init = ("aXbX"):find("X", 3),
  }
end`, nil)
	want := map[string]any{"trimmed": 10000.0, "date": "09.12.2026", "words": 3.0, "a": 4.0, "b": 6.0, "x": "42", "plain": 2.0, "init": 4.0}
	if err != nil || fmt.Sprint(result) != fmt.Sprint(want) {
		t.Fatalf("got %v, %v", result, err)
	}
	// Patterns that backtrack too long, also those an estimate missed.
	for name, src := range map[string]string{
		"frontier":       `string.rep("f", 61):find(string.rep("%f[f]*", 12) .. "y")`,
		"deep recursion": `string.rep("f", 999000):find("[f]*")`,
	} {
		start := time.Now()
		_, err := run(t, "function aimc_main(s) local x = "+src+" return {} end", nil)
		if d := time.Since(start); d > time.Second {
			t.Errorf("%s: took %v", name, d)
		}
		if err == nil && name != "deep recursion" {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestNoStateBetweenRuns(t *testing.T) {
	script, err := Compile(`
counter = (counter or 0) + 1
function aimc_main(s) calls = (calls or 0) + 1; return { n = calls } end`, limits)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		result, err := script.Run(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if result["n"] != 1.0 {
			t.Fatalf("got %v, a global survived the previous run", result["n"])
		}
	}
}

func TestSandbox(t *testing.T) {
	cases := map[string]string{
		"io":               `function aimc_main(s) return { x = io.open("/etc/passwd") } end`,
		"os":               `function aimc_main(s) os.exit(1) end`,
		"require":          `function aimc_main(s) require("os") end`,
		"loadstring":       `function aimc_main(s) return loadstring("return 1")() end`,
		"dofile":           `function aimc_main(s) dofile("/etc/passwd") end`,
		"debug":            `function aimc_main(s) return debug.getinfo(1) end`,
		"endless loop":     `function aimc_main(s) while true do end end`,
		"deep recursion":   `local function f(n) return f(n + 1) + 1 end function aimc_main(s) return { x = f(1) } end`,
		"string.rep":       `function aimc_main(s) return { x = string.rep("x", 1e9) } end`,
		"huge table":       `function aimc_main(s) local t = {} for i = 1, 1e9 do t[i] = i end return t end`,
		"no aimc_main":     `function main(s) return {} end`,
		"not a table":      `function aimc_main(s) return 5 end`,
		"NaN":              `function aimc_main(s) return { x = 0/0 } end`,
		"infinite number":  `function aimc_main(s) return { x = 1/0 } end`,
		"error":            `function aimc_main(s) error("broken") end`,
		"table result":     `function aimc_main(s) return { x = {} } end`,
		"shared subtables": `function aimc_main(s) local a = 1; for i = 1, 30 do a = {x = a, y = a} end; return {sink = a} end`,
		"gsub":             `function aimc_main(s) local x = string.rep("x", 2^20); return { x = x:gsub(".", x) } end`,
		"gsub table":       `function aimc_main(s) return { x = string.gsub(string.rep("a", 2^20), "a", { a = string.rep("b", 1024) }) } end`,
		"gsub function":    `function aimc_main(s) local b = string.rep("b", 2^20); return { x = string.gsub(string.rep("a", 1000), "a", function() return b end) } end`,
		"nested captures":  `function aimc_main(s) local p = string.rep("(", 1048576); for i = 1, 5 do p = p .. p end; string.find("", p); return {} end`,
		"many captures":    `function aimc_main(s) return { x = string.find("a", string.rep("(a)", 33)) } end`,
	}
	for name, source := range cases {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			if _, err := run(t, source, map[string]any{}); err == nil {
				t.Fatal("no error")
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Fatalf("took %v", d)
			}
		})
	}
}

func TestWorkIsBounded(t *testing.T) {
	// The step budget stops these, long before the time limit would.
	steps := Limits{Timeout: 10 * time.Second, CallStackSize: 256, RegistryMaxSize: 65536, Workers: workers}
	// These call Go functions many times in one library call, each within
	// the budget; the time limit stops them.
	short := limits
	for name, c := range map[string]struct {
		limits Limits
		source string
		want   string
	}{
		"backtracking":           {steps, `string.rep("a", 30):find(string.rep("a*", 30) .. "b")`, "too many steps"},
		"method":                 {steps, `string.rep("a", 5000):match("a*a*a*b")`, "too many steps"},
		"optional chain":         {steps, `string.find(string.rep("a", 40), string.rep("a?", 40) .. "b")`, "too many steps"},
		"back-references":        {steps, `string.rep("a", 9999):find("(.-)%1%1%1x")`, "too many steps"},
		"long literal":           {steps, `string.rep("a", 4000):find("a*" .. string.rep("a", 2000) .. "b")`, "too many steps"},
		"wide set":               {steps, `string.rep("a", 2^20):find("[" .. string.rep("b", 4090) .. "]")`, "too many steps"},
		"gmatch":                 {steps, `string.gmatch(string.rep("a", 5000), "a*a*a*b")()`, "too many steps"},
		"gsub with Go function":  {short, `(function() local t = setmetatable({}, { __index = table.concat }); for i = 1, 100000 do t[i] = "" end; return string.gsub(string.rep("a", 20000), "x*", t) end)()`, "execution deadline exceeded"},
		"sort with Go function":  {short, `(function() local a = string.rep("a", 2^20); local t = {}; for i = 1, 2000 do t[i] = (i % 2 == 0) and a or a .. "b" end; table.sort(t, string.upper) end)()`, "execution deadline exceeded"},
		"format with __tostring": {short, `(function() local t = setmetatable({}, { __tostring = table.concat }); for i = 1, 100000 do t[i] = "" end; local a = {}; for i = 1, 20000 do a[i] = t end; return string.format(string.rep("%s", 20000), unpack(a)) end)()`, "execution deadline exceeded"},
	} {
		t.Run(name, func(t *testing.T) {
			script, err := Compile("function aimc_main(s) local x = "+c.source+" return {} end", c.limits)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			_, err = script.Run(context.Background(), nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Fatalf("took %v", d)
			}
		})
	}
}

func TestStringsLikeLua51(t *testing.T) {
	for expr, want := range map[string]string{
		`string.format("%.2f", "3.14159")`:                                         "3.14",
		`string.format("%x", "255")`:                                               "ff",
		`string.format("%d", "3.7")`:                                               "3",
		`string.format("%u", 3)`:                                                   "3",
		`string.format("%x", -1)`:                                                  "ffffffffffffffff",
		`string.format("%g", 0.1 + 0.2)`:                                           "0.3",
		`string.format("%g", 1234567)`:                                             "1.23457e+06",
		`string.format("%5.1f|%-5s|%#x", 1.5, "ab", 31)`:                           "  1.5|ab   |0x1f",
		`#string.format("%c", 200)`:                                                "1",
		`string.format("%q", "a\"\\\0")`:                                           `"a\"\\\000"`,
		`string.format("%.1f %%", 12.34, 99)`:                                      "12.3 %",
		`string.format("%5s|%.1s", "é", "abc")`:                                    "   é|a",
		`string.format("%q", "\r")`:                                                `"\r"`,
		`string.format("%x", 2^63)`:                                                "8000000000000000",
		`string.format("%+x|% x|%#x|%#x", 255, 255, 0, 255)`:                       "ff|ff|0|0xff",
		`string.format("%#06x|%#06X|%#-6x|%#6x|%#04x", 255, 255, 255, 255, 1)`:     "0x00ff|0X00FF|0xff  |  0xff|0x01",
		`string.format("%E|%+f|% g", 1/0, 1/0, 0/0)`:                               "INF|+inf| nan",
		`string.gmatch("b" .. string.rep("a", 30), string.rep("a*", 30) .. "b")()`: "b",
		`string.format("%f", 1/0)`:                                                 "inf",
		`select("#", string.gmatch("ab", "^a")())`:                                 "0",
		`string.gmatch("^ab", "^a")()`:                                             "^a",
		`table.concat({ "a", "b", "c" }, ",")`:                                     "a,b,c",
		`table.concat({ 0.1 + 0.2, 1 }, ",")`:                                      "0.3,1",
		`string.gsub(0.1 + 0.2, "%.", ",")`:                                        "0,3",
		`string.match(1/3, "^0%.(%d+)$")`:                                          "33333333333333",
		`string.upper(1e15)`:                                                       "1E+15",
		`string.len(0.1 + 0.2)`:                                                    "3",
		`(function() local t = { "c", "a", "b" }; table.sort(t); return table.concat(t, " ") end)()`:                                  "a b c",
		`(function() local t = { "c", "a", "b" }; table.sort(t, function(x, y) return x > y end); return table.concat(t, " ") end)()`: "c b a",
	} {
		result, err := run(t, "function aimc_main(s) return { x = tostring("+expr+") } end", nil)
		if err != nil || result["x"] != want {
			t.Errorf("%s: got %q, %v; want %q", expr, result["x"], err, want)
		}
	}
	for expr, want := range map[string]string{
		`string.match("x", "%")`:       "ends with '%'",
		`string.format("%d %d", 1)`:    "no value",
		`string.format("%d", "abc")`:   "number",
		`table.concat({ {} })`:         "invalid value",
		`string.format("%d", 0/0)`:     "no integer",
		`string.format("%x", 1/0)`:     "no integer",
		`string.format("%------d", 1)`: "repeated flags",
		`string.rep("ab", 2^62)`:       "result longer than",
		`(function() local a = string.rep("a", 2^20); local t = {}; for i = 1, 200 do t[i] = a end; return string.format(string.rep("%s", 200), unpack(t)) end)()`: "result longer than",
		`(function() local a = string.rep("a", 2^20); return table.concat({ a, a }) end)()`:                                                                        "result longer than",
	} {
		_, err := run(t, "function aimc_main(s) local x = "+expr+" return {} end", nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", expr, err, want)
		}
	}
}

func TestSyntaxError(t *testing.T) {
	_, err := Compile(`function aimc_main(s) return { x = 1 + } end`, limits)
	if err == nil || !strings.Contains(err.Error(), "syntax") {
		t.Fatalf("got %v", err)
	}
}

func TestScriptError(t *testing.T) {
	// Only an error raised while aimc_main runs can come from a missing source.
	for source, want := range map[string]bool{
		`function aimc_main(s) return { x = s.a + 1 } end`: true,
		`error("at load") function aimc_main(s) end`:       false,
		`function aimc_main(s) while true do end end`:      false,
	} {
		_, err := run(t, source, nil)
		var scriptErr *ScriptError
		if err == nil || errors.As(err, &scriptErr) != want {
			t.Errorf("%s: got %v (%T)", source, err, err)
		}
	}
	// A Go panic is a bug, not the script's error.
	var scriptErr *ScriptError
	if errors.As(wrap(context.Background(), &lua.ApiError{Type: lua.ApiErrorPanic, Object: lua.LString("bug")}), &scriptErr) {
		t.Fatal("a panic is a ScriptError")
	}
}

func TestBlockDependencies(t *testing.T) {
	const script = `--[=[ basyx-studio-blocks/2 rev=1
{"outputs":[{"sinkId":"y","from":{"kind":"source","id":"wrong"}}]}
]=]
local function num(value) return tonumber(value) end
function aimc_main(sources)
 local v, result = {}, {}
 do
  local value = sources.x
  if sources.gate then v[1] = num(value) end
 end
 do
  local value = v[1]
  if value ~= nil then result.y = value end
 end
 return result
end`
	check := func(s string) map[string][]string {
		t.Helper()
		compiled, err := Compile(s, Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return compiled.Inputs
	}
	if got := check(`function aimc_main(s) local v,r={},{} do v[8]=s.a end do v[10]=s.b end do r.x=v[0010] end return r end`); got != nil {
		t.Fatal(got)
	}
	if ids := check(script)["y"]; strings.Join(ids, ",") != "gate,x" {
		t.Fatal(ids)
	}
	for old, replacement := range map[string]string{
		"sources.x": "sources[sources.key]", "return tonumber(value)": "shared=value return tonumber(value)",
		"v[1] = num(value)": "v[1] = num(value) v[2]=1", "result.y": "result[sources.key]",
		"local value = v[1]": "value = v[1]", "return result": "return other", "num(value) end": "(function() return sources.z end)() end",
		"local value = sources.x": "local value = sources", "if sources.gate": "if sources.gate then return {} end if sources.gate",
	} {
		if got := check(strings.Replace(script, old, replacement, 1)); got != nil {
			t.Errorf("%s: %v", replacement, got)
		}
	}
}
