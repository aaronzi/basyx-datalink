// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

//go:build integration && kubernetes

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse-aascw/aas-client3.2-golang/client"
)

type patchResponse struct {
	http.ResponseWriter
	status int
}

func (r *patchResponse) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

type patchCounts struct{ attempts, accepted int }

func (c *patchCounts) record(status int) {
	c.attempts++
	if status >= 200 && status < 300 {
		c.accepted++
	}
}

func TestHandoffCounts(t *testing.T) {
	var c patchCounts
	c.record(503)
	c.record(204)
	if c.attempts != 2 || c.accepted != 1 {
		t.Fatal(c)
	}
	c.record(204)
	if c.accepted != 2 {
		t.Fatal(c)
	}
}

// TestFailover runs two replicas of DataLink in a Kubernetes cluster, as
// the Helm chart does, and takes away the one that runs the mapping that
// writes to a device, once by a graceful stop and once frozen, as after a
// crash or a hang: the other replica takes its AIMCs over, and the device
// gets each change once or not at all, never twice. It needs kubectl for a cluster whose nodes
// are containers on the Docker network "kind", and the image of DataLink
// there, named by DATALINK_IMAGE:
//
//	kind create cluster
//	docker build -t datalink:test . && kind load docker-image datalink:test
//	DATALINK_IMAGE=datalink:test go test -tags integration,kubernetes -run TestFailover ./cmd/datalink/
func TestFailover(t *testing.T) {
	failoverTest(t, false)
}

// TestLoadedHandoff runs separately from CI's -run TestFailover.
// Run with -count=3 for three independent stop and freeze trials.
func TestLoadedHandoff(t *testing.T) {
	failoverTest(t, true)
}

func failoverTest(t *testing.T, loaded bool) {
	image := os.Getenv("DATALINK_IMAGE")
	if image == "" {
		t.Fatal("DATALINK_IMAGE names the image of DataLink in the cluster")
	}
	// The pods reach BaSyx Go through the nodes' network. It joins at the
	// start: connected later, its published port refused connections on
	// GitHub's runners.
	aasNetworks = []string{"kind"}
	t.Cleanup(func() { aasNetworks = nil })
	st := basyx(t, false, "", noProvider)
	ip := docker(t, "inspect", "-f", `{{(index .NetworkSettings.Networks "kind").IPAddress}}`, st.aas.GetContainerID())

	// Enough that each replica owns some: the hash is over random pod names.
	const aimcs = 20
	failover := "urn:datalink:test:failover"
	postJSON(t, st.url, failoverSubmodel(failover, aimcs))
	for i := range aimcs {
		postJSON(t, st.url, failoverAIMC(t, fmt.Sprintf("%s:aimc:%d", failover, i), failover, i))
	}

	// The device, an HTTP endpoint in this process that the pods reach
	// through the gateway of the nodes' network, and an AID of its own.
	device := &httpDevice{}
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/api/", device)
	if loaded {
		// Count repeated PATCH attempts even if a later request overwrites
		// the evidence in the repository. Each input sequence is unique.
		dst, err := url.Parse(st.url)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(dst)
		var mu sync.Mutex
		seen := map[string]patchCounts{}
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/Output") {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
				_ = r.Body.Close()
				r.Body = io.NopCloser(bytes.NewReader(body))
				resp := &patchResponse{ResponseWriter: w}
				proxy.ServeHTTP(resp, r)
				key := r.URL.Path + " " + string(body)
				mu.Lock()
				c := seen[key]
				c.record(resp.status)
				seen[key] = c
				mu.Unlock()
				return
			}
			proxy.ServeHTTP(w, r)
		})
		t.Cleanup(func() {
			mu.Lock()
			defer mu.Unlock()
			attempts, successes, repeats := 0, 0, 0
			for key, counts := range seen {
				attempts += counts.attempts
				successes += counts.accepted
				if counts.attempts > 1 {
					t.Logf("%s attempted %d times, accepted %d times", key, counts.attempts, counts.accepted)
					repeats += max(counts.accepted-1, 0)
				}
			}
			t.Logf("output PATCH attempts %d, successes %d, repeated successes %d", attempts, successes, repeats)
			if successes == 0 || repeats > 0 {
				t.Error("missing observation or duplicate output PATCH")
			}
		})
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	var gateway string
	for g := range strings.FieldsSeq(docker(t, "network", "inspect", "kind", "-f", "{{range .IPAM.Config}}{{.Gateway}} {{end}}")) {
		if !strings.Contains(g, ":") {
			gateway = g
		}
	}
	if host := os.Getenv("DATALINK_TEST_HOST_IP"); loaded && host != "" {
		if net.ParseIP(host).To4() == nil {
			t.Fatal("DATALINK_TEST_HOST_IP must be an IPv4 address reachable from the pods")
		}
		gateway = host
	}
	origin := fmt.Sprintf("http://%s:%d", gateway, l.Addr().(*net.TCPAddr).Port)
	waitForDemo(t, client.Server{HTTPClient: http.DefaultClient, BaseURL: st.url})
	aid := getJSON(t, http.DefaultClient, st.url, aidID)
	aid["id"] = failover + ":aid"
	aid["submodelElements"] = []any{child(aid["submodelElements"], "InterfaceHTTP")}
	setBase(aid, "InterfaceHTTP", origin+"/api/")
	noSecurity(aid, "InterfaceHTTP")
	addProperty(aid, "InterfaceHTTP", "voltage_l1", map[string]string{"href": "setpoint", "htv_methodName": "PUT"})
	postJSON(t, st.url, aid)
	setpoints := failover + ":setpoints"
	postJSON(t, st.url, map[string]any{"modelType": "Submodel", "id": setpoints, "idShort": "Setpoints",
		"submodelElements": []any{map[string]any{"modelType": "Property", "idShort": "Setpoint", "valueType": "xs:double", "value": "0"}}})
	write := failover + ":aimc:write"
	postJSON(t, st.url, failoverWriteAIMC(t, write, reference(setpoints, "Setpoint"),
		reference(failover+":aid", "InterfaceHTTP", "InteractionMetadata", "properties", "setpoint")))
	writePlan := write + "#0"
	var ns string // the namespace of DataLink, set below
	// written sets the setpoint and waits until the device has it.
	written := func(t *testing.T, value string, within time.Duration) {
		t.Helper()
		patchSetpoint(t, st.url, setpoints, value)
		deadline := time.Now().Add(within)
		for !slices.Contains(device.got(), "PUT /api/setpoint application/json "+value) {
			if time.Now().After(deadline) {
				var lines []string
				for _, pod := range strings.Fields(kubectl(t, nil, "-n", ns, "get", "pods", "-l", "app=datalink", "-o", "jsonpath={.items[*].metadata.name}")) {
					for _, line := range strings.Split(kubectl(t, nil, "-n", ns, "logs", pod), "\n") {
						if strings.Contains(line, writePlan) {
							lines = append(lines, pod+": "+line)
						}
					}
				}
				t.Fatalf("the device did not get %s within %s: %q; the log of the mapping:\n%s", value, within, device.got(), strings.Join(lines, "\n"))
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	set := func(t *testing.T, value string) {
		t.Helper()
		for i := range aimcs {
			patchValue(t, st.url, failover, fmt.Sprintf("Input%d", i), value)
		}
	}
	// Drive all 20 sources at 2 Hz on both sides of each ownership change.
	load := func(t *testing.T, phase string, seconds int) {
		if !loaded {
			return
		}
		start := time.Now()
		for i := range seconds * 2 {
			set(t, fmt.Sprintf("%s-%d", phase, i))
			time.Sleep(time.Until(start.Add(time.Duration(i+1) * 500 * time.Millisecond)))
		}
	}
	// arrived waits until every output has the value.
	arrived := func(t *testing.T, value string, deadline time.Time) {
		t.Helper()
		for {
			sm := getJSON(t, http.DefaultClient, st.url, failover)
			var missing []string
			for _, e := range sm["submodelElements"].([]any) {
				e := e.(map[string]any)
				if strings.HasPrefix(e["idShort"].(string), "Output") && e["value"] != value {
					missing = append(missing, e["idShort"].(string))
				}
			}
			if len(missing) == 0 && !time.Now().After(deadline) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("missed deadline %s for %q, missing %v", deadline, value, missing)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}

	ns = fmt.Sprintf("datalink-failover-%d", time.Now().UnixNano())
	kubectl(t, nil, "create", "namespace", ns)
	t.Cleanup(func() { _ = exec.Command("kubectl", "delete", "namespace", ns, "--wait=false").Run() })
	manifest := fmt.Sprintf(failoverManifests, ns, ip, image, gateway, origin, failover+":aid", setpoints)
	if loaded {
		manifest = strings.Replace(manifest, "http://"+ip+":5004", origin, 1)
	}
	kubectl(t, strings.NewReader(manifest), "apply", "-f", "-")
	kubectl(t, nil, "-n", ns, "rollout", "status", "deployment/datalink", "--timeout=3m")

	set(t, "a")
	arrived(t, "a", time.Now().Add(time.Minute))
	// owners gives the AIMC plans each replica runs now, from its log.
	owners := func(t *testing.T) map[string][]string {
		t.Helper()
		found := map[string][]string{}
		for _, pod := range strings.Fields(kubectl(t, nil, "-n", ns, "get", "pods", "-l", "app=datalink", "-o", "jsonpath={.items[*].metadata.name}")) {
			running := map[string]bool{}
			for _, line := range strings.Split(kubectl(t, nil, "-n", ns, "logs", pod), "\n") {
				var entry struct{ Msg, Plan string }
				if json.Unmarshal([]byte(line), &entry) != nil || !strings.HasPrefix(entry.Plan, failover+":aimc:") {
					continue
				}
				switch entry.Msg {
				case "plan started":
					running[entry.Plan] = true
				case "plan stopped":
					delete(running, entry.Plan)
				}
			}
			for plan := range running {
				found[pod] = append(found[pod], plan)
			}
		}
		return found
	}
	if running := owners(t); len(running) != 2 {
		t.Fatalf("the AIMCs run on %d replicas, want both", len(running))
	}
	// The mapping that writes to the device takes its first values
	// silently, so the setpoint changes only after that.
	for deadline := time.Now().Add(time.Minute); !slices.ContainsFunc(slices.Collect(maps.Values(owners(t))), func(plans []string) bool { return slices.Contains(plans, writePlan) }); time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatal("no replica runs the mapping that writes to the device")
		}
	}
	time.Sleep(3 * time.Second)
	written(t, "1", time.Minute)
	leases := func(t *testing.T) []string {
		t.Helper()
		return strings.Fields(kubectl(t, nil, "-n", ns, "get", "leases", "-l", "basyx.eclipse.org/datalink=datalink", "-o", "jsonpath={.items[*].metadata.name}"))
	}

	// victim gives the replica that runs the mapping that writes to the
	// device.
	victim := func(t *testing.T) string {
		t.Helper()
		for pod, plans := range owners(t) {
			if slices.Contains(plans, writePlan) {
				return pod
			}
		}
		t.Fatal("no replica runs the mapping that writes to the device")
		return ""
	}
	// movedFrom waits until another replica than the pod runs the mapping
	// that writes to the device.
	movedFrom := func(t *testing.T, pod string, start, deadline time.Time) {
		t.Helper()
		for {
			for other, plans := range owners(t) {
				if other != pod && slices.Contains(plans, writePlan) && !time.Now().After(deadline) {
					t.Logf("observed new owner after %s", time.Since(start).Round(time.Millisecond))
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("the mapping that writes to the device did not leave %s", pod)
			}
			time.Sleep(time.Second)
		}
	}

	t.Run("a stopped replica's AIMCs move within 20 s", func(t *testing.T) {
		pod := victim(t)
		// The ReplicaSet removes the pod with the lowest cost, and starts none.
		kubectl(t, nil, "-n", ns, "annotate", "pod", pod, "controller.kubernetes.io/pod-deletion-cost=-1000")
		load(t, "before-stop", 3)
		start := time.Now()
		kubectl(t, nil, "-n", ns, "scale", "deployment/datalink", "--replicas=1")
		load(t, "during-stop", 6)
		// The replica deletes its Lease after its plans stopped, so the new
		// value can only arrive through the other replica.
		for slices.Contains(leases(t), "datalink."+pod) {
			if time.Since(start) > 20*time.Second {
				t.Fatalf("the stopped replica %s kept its Lease", pod)
			}
			time.Sleep(200 * time.Millisecond)
		}
		set(t, "b")
		takeover := start.Add(20 * time.Second)
		arrived(t, "b", takeover)
		t.Logf("all values arrived %s after the stop", time.Since(start).Round(time.Second))
		movedFrom(t, pod, start, takeover)
		written(t, "2", 20*time.Second)
	})

	t.Run("a frozen replica's AIMCs move within 45 s", func(t *testing.T) {
		kubectl(t, nil, "-n", ns, "scale", "deployment/datalink", "--replicas=2")
		kubectl(t, nil, "-n", ns, "rollout", "status", "deployment/datalink", "--timeout=2m")
		deadline := time.Now().Add(time.Minute)
		for len(owners(t)) < 2 { // the new replica takes AIMCs 15 s after it joined
			if time.Now().After(deadline) {
				t.Fatal("the new replica took no AIMCs")
			}
			time.Sleep(time.Second)
		}
		set(t, "c")
		arrived(t, "c", time.Now().Add(time.Minute))
		written(t, "3", 20*time.Second)
		pod := victim(t)
		// SIGSTOP on the node: the replica neither renews nor deletes its
		// Lease, as after a crash or a hang, and the pod stays, so no
		// replacement joins.
		node := kubectl(t, nil, "-n", ns, "get", "pod", pod, "-o", "jsonpath={.spec.nodeName}")
		container := strings.TrimPrefix(kubectl(t, nil, "-n", ns, "get", "pod", pod, "-o", "jsonpath={.status.containerStatuses[0].containerID}"), "containerd://")
		pid := docker(t, "exec", node, "crictl", "inspect", "-o", "go-template", "--template", "{{.info.pid}}", container)
		load(t, "before-freeze", 3)
		start := time.Now()
		docker(t, "exec", node, "kill", "-STOP", pid)
		load(t, "during-freeze", 18)
		set(t, "d")
		takeover := start.Add(45 * time.Second)
		arrived(t, "d", takeover)
		t.Logf("all values arrived %s after the freeze", time.Since(start).Round(time.Second))
		movedFrom(t, pod, start, takeover)
		written(t, "4", 20*time.Second)
		deadline = time.Now().Add(time.Minute)
		for slices.Contains(leases(t), "datalink."+pod) {
			if time.Now().After(deadline) {
				t.Fatalf("the expired Lease of %s is still there", pod)
			}
			time.Sleep(time.Second)
		}
	})

	// Each change reached the device once: the replica that took the
	// mapping over took the value it found without writing it.
	time.Sleep(3 * time.Second)
	want := []string{}
	for _, v := range []string{"1", "2", "3", "4"} {
		want = append(want, "PUT /api/setpoint application/json "+v)
	}
	if got := device.got(); !slices.Equal(got, want) {
		t.Errorf("the device got %q, want each value once: %q", got, want)
	}
}

// failoverManifests are DataLink with two replicas and the Role the chart
// gives them. Arguments: the namespace, BaSyx Go's address, the image, the
// device's address and origin, its AID and the submodel that may drive it.
const failoverManifests = `apiVersion: v1
kind: ServiceAccount
metadata:
  name: datalink
  namespace: %[1]s
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: datalink
  namespace: %[1]s
rules:
  - apiGroups: [coordination.k8s.io]
    resources: [leases]
    verbs: [list, create, patch, delete]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: datalink
  namespace: %[1]s
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: datalink
subjects:
  - kind: ServiceAccount
    name: datalink
    namespace: %[1]s
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: datalink
  namespace: %[1]s
data:
  datalink.yaml: |
    aas:
      submodelRepository: http://%[2]s:5004
    events:
      source: feed
      feed:
        interval: 200ms
      resync: 10m
    replicas:
      lease: kubernetes
    allowlist:
      - %[4]s
    devices:
      writes:
        allow:
          - aid: %[6]s
            interface: InterfaceHTTP
            origin: %[5]s
            properties: [setpoint]
            from: [%[7]s]
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: datalink
  namespace: %[1]s
spec:
  replicas: 2
  selector:
    matchLabels:
      app: datalink
  template:
    metadata:
      labels:
        app: datalink
    spec:
      serviceAccountName: datalink
      containers:
        - name: datalink
          image: %[3]s
          imagePullPolicy: IfNotPresent
          args: [-config, /etc/datalink/datalink.yaml]
          readinessProbe:
            httpGet:
              path: /readyz
              port: 8081
            periodSeconds: 2
          volumeMounts:
            - name: config
              mountPath: /etc/datalink
      volumes:
        - name: config
          configMap:
            name: datalink
`

// failoverSubmodel has the properties InputN, the AAS sources, and
// OutputN, the sinks.
func failoverSubmodel(id string, n int) map[string]any {
	var elements []any
	for _, name := range []string{"Input", "Output"} {
		for i := range n {
			elements = append(elements, map[string]any{"idShort": fmt.Sprintf("%s%d", name, i), "modelType": "Property", "valueType": "xs:string", "value": ""})
		}
	}
	return map[string]any{"id": id, "idShort": "Failover", "modelType": "Submodel", "submodelElements": elements}
}

// failoverAIMC copies InputN of the submodel to OutputN, polled every
// second. It is the first mapping of the demo's AIMC with other references.
func failoverAIMC(t *testing.T, id, submodel string, n int) map[string]any {
	t.Helper()
	b, err := os.ReadFile("../../testdata/pm-200.json")
	if err != nil {
		t.Fatal(err)
	}
	var env struct{ Submodels []map[string]any }
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	var aimc map[string]any
	for _, sm := range env.Submodels {
		if sm["id"] == aimcID {
			aimc = sm
		}
	}
	list := aimc["submodelElements"].([]any)[0].(map[string]any)
	mapping := list["value"].([]any)[0].(map[string]any)
	polling := list["value"].([]any)[1].(map[string]any)["value"].([]any)[0] // DefaultPollingInterval
	polling.(map[string]any)["value"] = "1"
	point := func(entry any, kind, element string) any {
		for _, e := range entry.(map[string]any)["value"].([]any) {
			e := e.(map[string]any)
			switch e["idShort"] {
			case kind:
				e["value"] = map[string]any{"type": "ModelReference", "keys": []any{
					map[string]any{"type": "Submodel", "value": submodel},
					map[string]any{"type": "Property", "value": element},
				}}
			case kind + "Id":
				e["value"] = "value"
			}
		}
		return entry
	}
	for _, e := range mapping["value"].([]any) {
		e := e.(map[string]any)
		switch e["idShort"] {
		case "Sources":
			e["value"] = []any{point(e["value"].([]any)[0], "Source", fmt.Sprintf("Input%d", n))}
		case "Sinks":
			e["value"] = []any{point(e["value"].([]any)[0], "Sink", fmt.Sprintf("Output%d", n))}
		}
	}
	mapping["value"] = append(mapping["value"].([]any), polling)
	list["value"] = []any{mapping}
	aimc["id"] = id
	return aimc
}

// failoverWriteAIMC has one mapping, from the source to the device sink,
// both with the ID setpoint.
func failoverWriteAIMC(t *testing.T, id string, source, to map[string]any) map[string]any {
	t.Helper()
	b, err := os.ReadFile("../../testdata/pm-200.json")
	if err != nil {
		t.Fatal(err)
	}
	var env struct{ Submodels []map[string]any }
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	for _, sm := range env.Submodels {
		if sm["id"] == aimcID {
			list := sm["submodelElements"].([]any)[0].(map[string]any)
			list["value"] = []any{writeMapping(list["value"].([]any)[0], source, []sink{{"setpoint", to}})}
			sm["id"] = id
			return sm
		}
	}
	t.Fatal("no AIMC in the demo")
	return nil
}

func postJSON(t *testing.T, base string, sm map[string]any) {
	t.Helper()
	b, _ := json.Marshal(sm)
	resp, err := http.Post(strings.TrimSuffix(base, "/")+"/submodels", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST %s: %s", sm["id"], resp.Status)
	}
}

func patchValue(t *testing.T, base, id, element, value string) {
	t.Helper()
	b, _ := json.Marshal(value)
	req, _ := http.NewRequest(http.MethodPatch, submodelURL(base, id)+"/submodel-elements/"+element+"/$value", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("PATCH %s: %s", element, resp.Status)
	}
}

func kubectl(t *testing.T, stdin *strings.Reader, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "kubectl", args...)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}
