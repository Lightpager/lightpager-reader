package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
	"text/template"

	"go.yaml.in/yaml/v3"
)

const (
	chartFolder = "chart/"
	plainFile   = "testdata/kubernetes-file.txt"
	digest      = "sha256:65c2dbaa0aa4d976e176a9a1820e49d42c10a88122d2c616008ea9ba046653c5"
)

// readObjects reads the objects of a text, by their kind.
func readObjects(t *testing.T, text string, into map[string]map[string]any) {
	t.Helper()
	for d := yaml.NewDecoder(strings.NewReader(text)); ; {
		var object map[string]any
		err := d.Decode(&object)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatalf("this is no YAML: %v\n%s", err, text)
		}
		kind := fmt.Sprint(object["kind"])
		if _, twice := into[kind]; twice || object["apiVersion"] == nil {
			t.Fatalf("there are two objects of the kind %s, or one without an apiVersion", kind)
		}
		into[kind] = object
	}
}

// helm makes the objects and the last words of the chart as Helm does, with the functions of Helm that the chart uses. clusterID is what Helm can look up
// in the cluster, and empty when it can look up nothing.
func helm(t *testing.T, clusterID string, set map[string]any) (objects map[string]map[string]any, notes string, err error) {
	t.Helper()
	read := func(name string) (out map[string]any) {
		raw, err := os.ReadFile(chartFolder + name) //nolint:gosec // The names stand here.
		if err == nil {
			err = yaml.Unmarshal(raw, &out)
		}
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	values, chart := read("values.yaml"), read("Chart.yaml")
	annotations, _ := chart["annotations"].(map[string]any)
	for name, value := range set {
		if _, known := annotations[name]; known {
			annotations[name] = value
			continue
		}
		at, keys := values, strings.Split(name, ".")
		for _, key := range keys[:len(keys)-1] {
			at, _ = at[key].(map[string]any)
		}
		if _, known := at[keys[len(keys)-1]]; !known {
			t.Fatalf("the chart has no value %s", name)
		}
		at[keys[len(keys)-1]] = value
	}
	data := map[string]any{
		"Values": values, "Chart": map[string]any{"AppVersion": chart["appVersion"], "Annotations": annotations},
		"Release": map[string]any{"Name": "lightpager-reader", "Namespace": "lightpager"},
	}
	functions := template.FuncMap{
		"quote":  func(v any) string { return fmt.Sprintf("%q", fmt.Sprint(v)) },
		"toJson": func(v any) (string, error) { raw, err := json.Marshal(v); return string(raw), err },
		"default": func(otherwise, v any) any {
			if v == nil || v == "" {
				return otherwise
			}
			return v
		},
		"required": func(message string, v any) (any, error) {
			if v == nil || v == "" {
				return nil, errors.New(message)
			}
			return v, nil
		},
		"lookup": func(apiVersion, kind, namespace, name string) map[string]any {
			if clusterID == "" || apiVersion != "v1" || kind != "Namespace" || namespace != "" || name != "kube-system" {
				return map[string]any{}
			}
			return map[string]any{"metadata": map[string]any{"uid": clusterID}}
		},
	}
	files, err := os.ReadDir(chartFolder + "templates")
	if err != nil {
		t.Fatal(err)
	}
	objects = map[string]map[string]any{}
	for _, file := range files {
		raw, err := os.ReadFile(path.Join(chartFolder, "templates", file.Name())) //nolint:gosec // They are the files of the chart.
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := template.New(file.Name()).Funcs(functions).Option("missingkey=error").Parse(string(raw))
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		if err := parsed.Execute(&out, data); err != nil {
			return nil, "", err
		}
		if file.Name() == "NOTES.txt" {
			notes = strings.TrimSpace(out.String())
		} else if strings.TrimSpace(out.String()) != "" {
			readObjects(t, out.String(), objects)
		}
	}
	return objects, notes, nil
}

// ours are the values that the command on the page of Lightpager sets, and what a release writes into the chart.
func ours(more map[string]any) map[string]any {
	set := map[string]any{
		"workspace": `Fernhill & "Sons"`, "cluster": "prod-eu", "address": "https://events.example.test/v1/runs/kubernetes/7f3a", "token": "{{token}}",
		"lightpager.com/registry": "registry.example.test", "lightpager.com/digest": digest,
	}
	maps.Copy(set, more)
	return set
}

func inside(t *testing.T, object any, names ...any) any {
	t.Helper()
	for _, name := range names {
		switch at := object.(type) {
		case map[string]any:
			key, _ := name.(string)
			object = at[key]
		case []any:
			i, _ := name.(int)
			if i >= len(at) {
				t.Fatalf("nothing stands at %v", names)
			}
			object = at[i]
		default:
			t.Fatalf("nothing stands at %v", names)
		}
	}
	return object
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTheChartAndThePlainFileMakeTheSameObjects(t *testing.T) {
	chart, _, err := helm(t, "", ours(nil))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(plainFile)
	if err != nil {
		t.Fatal(err)
	}
	filled := strings.NewReplacer("<workspace>", `"Fernhill & \"Sons\""`, "<cluster>", `"prod-eu"`, "<address>", `"https://events.example.test/v1/runs/kubernetes/7f3a"`,
		"<image>", `"registry.example.test/lightpager-reader:1.0.0@`+digest+`"`).Replace(string(raw))
	plain := map[string]map[string]any{}
	readObjects(t, filled, plain)
	if inside(t, plain["Namespace"], "metadata", "name") != "lightpager" {
		t.Errorf("the plain file makes the namespace %v, and the command makes lightpager", plain["Namespace"])
	}
	delete(plain, "Namespace")
	if a, b := slices.Sorted(maps.Keys(chart)), slices.Sorted(maps.Keys(plain)); !slices.Equal(a, b) {
		t.Fatalf("the chart makes %v, and the plain file %v", a, b)
	}
	for kind := range chart {
		if !reflect.DeepEqual(chart[kind], plain[kind]) {
			t.Errorf("the %s of the chart is\n%s\nand that of the plain file\n%s", kind, asJSON(t, chart[kind]), asJSON(t, plain[kind]))
		}
	}
}

func TestTheProgramMayOnlyListFiveKindsAndReadOneNamespace(t *testing.T) {
	const want = `[{"apiGroups":["apps"],"resources":["replicasets"],"verbs":["list","watch"]},` +
		`{"apiGroups":["apps"],"resources":["statefulsets","daemonsets"],"verbs":["list"]},` +
		`{"apiGroups":["batch"],"resources":["cronjobs","jobs"],"verbs":["list"]},` +
		`{"apiGroups":[""],"resourceNames":["kube-system"],"resources":["namespaces"],"verbs":["get"]}]`
	chart, _, err := helm(t, "", ours(nil))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(rights)
	if err != nil {
		t.Fatal(err)
	}
	page := map[string]map[string]any{}
	readObjects(t, string(raw), page)
	for name, role := range map[string]map[string]any{"the chart": chart["ClusterRole"], "the page of Lightpager": page["ClusterRole"]} {
		if got := asJSON(t, role["rules"]); got != want {
			t.Errorf("%s has the rights %s, want %s", name, got, want)
		}
	}
	if got := slices.Sorted(maps.Keys(chart)); !slices.Equal(got, []string{"ClusterRole", "ClusterRoleBinding", "Deployment", "NetworkPolicy", "Secret", "ServiceAccount"}) {
		t.Errorf("the chart makes %v, and another role would be another right", got)
	}

	pod := inside(t, chart["Deployment"], "spec", "template", "spec")
	container := inside(t, pod, "containers", 0)
	for name, c := range map[string]struct {
		got  any
		want string
	}{
		"the pod":        {inside(t, pod, "securityContext"), `{"runAsNonRoot":true,"seccompProfile":{"type":"RuntimeDefault"}}`},
		"the container":  {inside(t, container, "securityContext"), `{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"readOnlyRootFilesystem":true}`},
		"the image":      {inside(t, container, "image"), `"registry.example.test/lightpager-reader:1.0.0@` + digest + `"`},
		"the token":      {inside(t, pod, "volumes", 0, "secret"), `{"secretName":"lightpager-reader"}`},
		"the binding":    {inside(t, chart["ClusterRoleBinding"], "roleRef"), `{"apiGroup":"rbac.authorization.k8s.io","kind":"ClusterRole","name":"lightpager-reader"}`},
		"who has it":     {inside(t, chart["ClusterRoleBinding"], "subjects"), `[{"kind":"ServiceAccount","name":"lightpager-reader","namespace":"lightpager"}]`},
		"the ways in":    {inside(t, chart["NetworkPolicy"], "spec", "ingress"), `null`},
		"the directions": {inside(t, chart["NetworkPolicy"], "spec", "policyTypes"), `["Ingress","Egress"]`},
	} {
		if got := asJSON(t, c.got); got != c.want {
			t.Errorf("%s is %s, want %s", name, got, c.want)
		}
	}
	if env := asJSON(t, inside(t, container, "env")); strings.Contains(env, "{{token}}") {
		t.Errorf("the token stands in the environment of the pod: %s", env)
	}
}

func TestTheChartEndsWithTheLineOfTheClusterOrWithTheCommandThatPrintsIt(t *testing.T) {
	const id = "b0a1c2d3-1111-4222-8333-444455556666"
	for clusterID, want := range map[string]string{
		id: "lightpager:kubernetes:" + id,
		"": `kubectl get namespace kube-system -o jsonpath='lightpager:kubernetes:{.metadata.uid}{"\n"}'`,
	} {
		_, notes, err := helm(t, clusterID, ours(nil))
		if last := notes[strings.LastIndexByte(notes, '\n')+1:]; err != nil || last != want {
			t.Errorf("the chart ends with %q, %v, want %q", last, err, want)
		}
	}
}

func TestTheChartFitsAClusterWithRulesOfItsOwn(t *testing.T) {
	chart, _, err := helm(t, "", ours(map[string]any{
		"token": "", "tokenSecret": "made-by-us", "image.registry": "mirror.example.test/tools", "image.pullSecret": "mirror", "proxy": "http://proxy.example.test:3128",
		"networkPolicy.ports": []any{443, 16443, 3128}, "tolerations": []any{map[string]any{"key": "tools", "operator": "Exists"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	pod := inside(t, chart["Deployment"], "spec", "template", "spec")
	if chart["Secret"] != nil {
		t.Error("the chart makes a Secret beside the one of the customer")
	}
	for name, want := range map[string]string{ //nolint:gosec // It is the name of a Secret.
		"volumes":          `"secretName":"made-by-us"`,
		"imagePullSecrets": `[{"name":"mirror"}]`,
		"tolerations":      `[{"key":"tools","operator":"Exists"}]`,
		"containers":       `{"name":"HTTPS_PROXY","value":"http://proxy.example.test:3128"}`,
	} {
		if got := asJSON(t, inside(t, pod, name)); !strings.Contains(got, want) {
			t.Errorf("the %s are %s, want %s", name, got, want)
		}
	}
	if got := inside(t, pod, "containers", 0, "image"); got != "mirror.example.test/tools/lightpager-reader:1.0.0@"+digest {
		t.Errorf("the image is %v", got)
	}
	if got := asJSON(t, inside(t, chart["NetworkPolicy"], "spec", "egress")); !strings.Contains(got, `{"port":3128,"protocol":"TCP"}`) {
		t.Errorf("the program may go out to %s", got)
	}
	if chart, _, err := helm(t, "", ours(map[string]any{"networkPolicy.enabled": false})); err != nil || chart["NetworkPolicy"] != nil {
		t.Errorf("without the network rule the chart makes %v, %v", slices.Collect(maps.Keys(chart)), err)
	}
	if chart, _, err := helm(t, "", ours(map[string]any{"image.digest": "sha256:of-their-own"})); err != nil ||
		inside(t, chart["Deployment"], "spec", "template", "spec", "containers", 0, "image") != "registry.example.test/lightpager-reader:1.0.0@sha256:of-their-own" {
		t.Errorf("the chart does not take the digest of the customer: %v, %v", chart["Deployment"], err)
	}
	for name, value := range map[string]string{
		"cluster": "cluster", "address": "address", "token": "token", "lightpager.com/registry": "image.registry", "lightpager.com/digest": "image.digest",
	} {
		if _, _, err := helm(t, "", ours(map[string]any{name: ""})); err == nil || !strings.Contains(err.Error(), "The value "+value+" is empty.") {
			t.Errorf("without %s the chart gives %v, want a sentence that names the value %s", name, err, value)
		}
	}
}
