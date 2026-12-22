// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build integration

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

// TestLuaMemoryLimit: in a container with little memory, transformations
// that allocate without end fail alone, again and again and at the same
// time, while another mapping keeps delivering and DataLink does not
// restart.
func TestLuaMemoryLimit(t *testing.T) {
	st := basyx(t, false, "", noProvider)
	waitForDemo(t, client.Server{HTTPClient: http.DefaultClient, BaseURL: st.url})

	runaways := []string{
		`function aimc_main(s) local x = "aaaaaaaaaaaaaaaa" while true do x = x .. x end end`,
		`function aimc_main(s) local t = {} t[67108863] = 1 return {} end`,
		`function aimc_main(s) local t = {} while true do local u = {} u[10000] = 1 t[#t + 1] = u end end`,
		`function aimc_main(s) local t, p = {}, string.rep("x", 2^20) while true do t[#t + 1] = table.concat({p}) .. #t end end`,
	}
	const values = "urn:datalink:test:lua:values"
	elements := []any{}
	for _, name := range []string{"Setpoint", "Output", "Runaway"} {
		elements = append(elements, map[string]any{"idShort": name, "modelType": "Property", "valueType": "xs:double", "value": "0"})
	}
	postSubmodel(t, st.url+"/submodels", map[string]any{"id": values, "idShort": "Values", "modelType": "Submodel", "submodelElements": elements})

	aimc := getJSON(t, http.DefaultClient, st.url, aimcID)
	mappings := aimc["submodelElements"].([]any)[0].(map[string]any)
	demo := mappings["value"].([]any)[1] // has a transformation
	mapping := func(lua, output string) map[string]any {
		m := writeMapping(demo, reference(values, "Setpoint"), []sink{{"value", reference(values, output)}})
		child(m["value"], "Transformation")["value"] = base64.StdEncoding.EncodeToString([]byte(lua))
		m["value"] = slices.DeleteFunc(m["value"].([]any), func(e any) bool { return e.(map[string]any)["idShort"] == "DefaultPollingInterval" })
		return m
	}
	all := []any{mapping(`function aimc_main(s) return { value = s.value * 2 } end`, "Output")}
	for _, lua := range runaways {
		all = append(all, mapping(lua, "Runaway"))
	}
	const id = "urn:datalink:test:lua:aimc"
	aimc["id"], aimc["idShort"], mappings["value"] = id, "LuaMappings", all
	postSubmodel(t, st.url+"/submodels", aimc)

	// The binary of the image, without waiting for the image.
	binary := filepath.Join(t.TempDir(), "datalink")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	ip, err := st.aas.ContainerIP(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	networks, err := st.aas.Networks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const memory = 256 << 20
	c, err := testcontainers.Run(t.Context(), "gcr.io/distroless/static-debian12:nonroot",
		network.WithNetworkName(nil, networks[0]),
		testcontainers.WithFiles(testcontainers.ContainerFile{HostFilePath: binary, ContainerFilePath: "/datalink", FileMode: 0o755}),
		testcontainers.WithEntrypoint("/datalink"),
		testcontainers.WithEnv(map[string]string{
			"DATALINK_AAS_SUBMODELREPOSITORY": fmt.Sprintf("http://%s:5004", ip),
			"DATALINK_POLLING_DEFAULT":        "200ms",
			"DATALINK_LUA_TIMEOUT":            "5s", // so that the memory is the limit on slow machines too
			"DATALINK_LUA_WORKERS":            "2",
			"DATALINK_LUA_MEMORYLIMITMIB":     "64",
			"DATALINK_ADMIN_TOKEN_ENV":        "TOKEN",
			"TOKEN":                           "lua-memory-limit",
		}),
		testcontainers.WithHostConfigModifier(func(h *container.HostConfig) {
			h.Memory, h.MemorySwap = memory, memory
		}),
		testcontainers.WithExposedPorts("8081/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/readyz").WithPort("8081/tcp").WithStartupTimeout(time.Minute)))
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatal(err)
	}
	logs := func() string {
		r, err := c.Logs(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		b, _ := io.ReadAll(r)
		return string(b)
	}

	const names = "memory limit of 64 MiB (lua.memoryLimitMiB)"
	for i := range runaways {
		plan := fmt.Sprintf("%s#%d", id, i+1)
		deadline := time.Now().Add(20 * time.Second)
		for !slices.ContainsFunc(strings.Split(logs(), "\n"), func(l string) bool {
			return strings.Contains(l, `"plan failing"`) && strings.Contains(l, plan) && strings.Contains(l, names)
		}) {
			if time.Now().After(deadline) {
				t.Fatalf("%s does not name the memory limit; log:\n%s", plan, logs())
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	// The same limit in a dry run.
	base, err := c.PortEndpoint(t.Context(), "8081/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"mapping": all[1], "values": map[string]any{"value": 1}})
	req, _ := http.NewRequest(http.MethodPost, base+"/dry-run", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer lua-memory-limit")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(b), names) {
		t.Errorf("dry run: %s %s", resp.Status, b)
	}

	// The other mapping delivers each change while the four keep failing.
	for i := range 10 {
		patchSetpoint(t, st.url, values, fmt.Sprint(i+1))
		want := fmt.Sprintf("%d.0", 2*(i+1)) // as BaSyx Go writes a double
		deadline := time.Now().Add(10 * time.Second)
		for {
			got := child(getJSON(t, http.DefaultClient, st.url, values)["submodelElements"], "Output")["value"]
			if got == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the output is %v, not %s; log:\n%s", got, want, logs())
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	state, err := c.Inspect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if s := state.State; !s.Running || s.OOMKilled || state.RestartCount != 0 || strings.Count(logs(), `"DataLink started"`) != 1 {
		t.Errorf("DataLink restarted or ran out of memory: %+v", s)
	}
}
