// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package luasandbox

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

var limits = Limits{Timeout: 200 * time.Millisecond, CallStackSize: 256, RegistryMaxSize: 65536}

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

func TestOverrunBlocksNextRun(t *testing.T) {
	// The bounds on library functions normally prevent this; an evaluation
	// that does not return in time must still be given up, and must keep the
	// next one from starting until it ends.
	script, err := Compile(`function aimc_main(s) return {} end`, Limits{Timeout: 10 * time.Millisecond, CallStackSize: 256, RegistryMaxSize: 65536})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	run := script.eval
	script.eval = func(ctx context.Context, s map[string]any) (map[string]any, error) {
		<-release // a library function the time limit can not interrupt
		return run(ctx, s)
	}
	start := time.Now()
	if _, err := script.Run(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "past the time limit") {
		t.Fatalf("got %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("gave up after %v", d)
	}
	if _, err := script.Run(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("got %v", err)
	}
	close(release)
	for {
		_, err := script.Run(context.Background(), nil)
		if err == nil {
			return
		}
		if !strings.Contains(err.Error(), "still running") {
			t.Fatal(err)
		}
		if time.Since(start) > 5*time.Second {
			t.Fatal("still blocked after the evaluation ended")
		}
		time.Sleep(time.Millisecond)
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
  return { a = a, n = n, b = b, c = c, d = d, e = e, f = f, g = g }
end`, nil)
	want := map[string]any{"a": "hell0 world", "n": 1.0, "b": "1 = x, 2 = y", "c": "aabbcc",
		"d": "50% of", "e": "a.b", "f": "1(2)3", "g": "-h-i-"}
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
	} {
		start := time.Now()
		_, err := run(t, "function aimc_main(s) local x = "+src+" return {} end", nil)
		if err == nil && name != "gsub, many matches" {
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

func TestMatchSteps(t *testing.T) {
	for pattern, repetitions := range map[string]int{
		"abc": 1, "%d+": 2, "(%d+)-(%d+)": 3, "[%]-]*x": 2, "a-b": 2, "%b()": 2, "%f[%w]%w+": 2, "a?b": 2,
		"(.-)%1": 3,
	} {
		if got, _ := matchSteps(pattern, 9); got != math.Pow(10, float64(repetitions)) {
			t.Errorf("%s: got %v, want %v", pattern, got, math.Pow(10, float64(repetitions)))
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
		"io":                  `function aimc_main(s) return { x = io.open("/etc/passwd") } end`,
		"os":                  `function aimc_main(s) os.exit(1) end`,
		"require":             `function aimc_main(s) require("os") end`,
		"loadstring":          `function aimc_main(s) return loadstring("return 1")() end`,
		"dofile":              `function aimc_main(s) dofile("/etc/passwd") end`,
		"debug":               `function aimc_main(s) return debug.getinfo(1) end`,
		"endless loop":        `function aimc_main(s) while true do end end`,
		"deep recursion":      `local function f(n) return f(n + 1) + 1 end function aimc_main(s) return { x = f(1) } end`,
		"string.rep":          `function aimc_main(s) return { x = string.rep("x", 1e9) } end`,
		"huge table":          `function aimc_main(s) local t = {} for i = 1, 1e9 do t[i] = i end return t end`,
		"no aimc_main":        `function main(s) return {} end`,
		"not a table":         `function aimc_main(s) return 5 end`,
		"NaN":                 `function aimc_main(s) return { x = 0/0 } end`,
		"infinite number":     `function aimc_main(s) return { x = 1/0 } end`,
		"error":               `function aimc_main(s) error("broken") end`,
		"table result":        `function aimc_main(s) return { x = {} } end`,
		"shared subtables":    `function aimc_main(s) local a = 1; for i = 1, 30 do a = {x = a, y = a} end; return {sink = a} end`,
		"backtracking":        `function aimc_main(s) local x = string.rep("a", 30); return { x = x:find(string.rep("a*", 30) .. "b") } end`,
		"backtracking method": `function aimc_main(s) local x = string.rep("a", 5000); return { x = x:match("a*a*a*b") } end`,
		"gsub":                `function aimc_main(s) local x = string.rep("x", 2^20); return { x = x:gsub(".", x) } end`,
		"gsub table":          `function aimc_main(s) return { x = string.gsub(string.rep("a", 2^20), "a", { a = string.rep("b", 1024) }) } end`,
		"gsub function":       `function aimc_main(s) local b = string.rep("b", 2^20); return { x = string.gsub(string.rep("a", 1000), "a", function() return b end) } end`,
		"optional chain":      `function aimc_main(s) return { x = string.find(string.rep("a", 40), string.rep("a?", 40) .. "b") } end`,
		"back-references":     `function aimc_main(s) return { x = string.rep("a", 9999):find("(.-)%1%1%1x") } end`,
		"nested captures":     `function aimc_main(s) local p = string.rep("(", 1048576); for i = 1, 5 do p = p .. p end; string.find("", p); return {} end`,
		"many captures":       `function aimc_main(s) return { x = string.find("a", string.rep("(a)", 33)) } end`,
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

func TestSyntaxError(t *testing.T) {
	_, err := Compile(`function aimc_main(s) return { x = 1 + } end`, limits)
	if err == nil || !strings.Contains(err.Error(), "syntax") {
		t.Fatalf("got %v", err)
	}
}
