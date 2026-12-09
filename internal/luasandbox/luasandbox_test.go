// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package luasandbox

import (
	"context"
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
	// The bound on patterns is what normally stops this; a Run that does not
	// return in time must still give up and keep the next one from starting.
	script, err := Compile(`function aimc_main(s) return {} end`, Limits{Timeout: time.Millisecond, CallStackSize: 256, RegistryMaxSize: 65536})
	if err != nil {
		t.Fatal(err)
	}
	script.busy <- struct{}{} // as if an earlier evaluation still ran
	if _, err := script.Run(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("got %v", err)
	}
	<-script.busy
	if _, err := script.Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestMatchSteps(t *testing.T) {
	for pattern, repetitions := range map[string]int{
		"abc": 1, "%d+": 2, "(%d+)-(%d+)": 3, "[%]-]*x": 2, "a-b": 2, "%b()": 2, "%f[%w]%w+": 2, "a?b": 1,
	} {
		if got, want := matchSteps(pattern, 9), math.Pow(10, float64(repetitions)); got != want {
			t.Errorf("%s: got %v, want %v", pattern, got, want)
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
