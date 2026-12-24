package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/lightpager/lightpager-reader/runs"
)

const (
	// planted stands wherever Kubernetes and Lightpager can put something that is not the program's business.
	planted = "planted-value"
	// podWord and ourWord are the tokens for Kubernetes and for Lightpager.
	podWord    = "word-of-the-pod"
	ourWord    = "word-of-the-connection"
	clusterUID = "b0a1c2d3-1111-4222-8333-444455556666"
	rights     = "testdata/kubernetes-rights.txt"
)

// world is a cluster and Lightpager around one program. Its clock runs ahead whenever everybody waits.
type world struct {
	*testing.T
	kubernetes *fakeKubernetes
	lightpager *fakeLightpager
	program    *program
	logs       *logBuffer
	began      time.Time
}

type logBuffer struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// inWorld runs a test. The test fills the cluster, starts the program with begin and lets time pass. At its end, nothing that was planted may have left
// the cluster or stand in the log, and the program may have asked for nothing that its role does not allow.
func inWorld(t *testing.T, test func(w *world)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		for name, token := range map[string]string{"kubernetes": podWord, "lightpager": ourWord} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(token+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		w := &world{T: t, kubernetes: newFakeKubernetes(t), lightpager: &fakeLightpager{told: map[string]told{}}, logs: &logBuffer{}, began: time.Now()}
		log := slog.New(slog.NewJSONHandler(w.logs, nil))
		w.program = &program{
			settings: settings{
				address: "https://events.example.test/v1/runs/kubernetes/7f3a", tokenFile: filepath.Join(dir, "lightpager"), name: "prod-eu", workspace: "Fernhill",
				kubernetes: "https://10.96.0.1:443", kubernetesTokenFile: filepath.Join(dir, "kubernetes"),
			},
			log: log, cluster: newCluster("prod-eu", log),
			client:     func() (*http.Client, error) { return &http.Client{Transport: wire{w.kubernetes}}, nil },
			lightpager: &http.Client{Transport: wire{w.lightpager}, CheckRedirect: noRedirect},
		}
		test(w)
		if strings.Contains(w.logs.String(), planted) || strings.Contains(w.lightpager.everything(), planted) {
			t.Errorf("a planted value left the cluster or stands in the log:\n%s", w.logs)
		}
		for _, token := range []string{podWord, ourWord} {
			if strings.Contains(w.logs.String(), token) {
				t.Errorf("the log holds the %s", token)
			}
		}
		if strings.Contains(w.logs.String(), "/v1/runs/") {
			t.Errorf("the log holds the address of the connection:\n%s", w.logs)
		}
		for _, m := range w.lightpager.sent(0) {
			if m.status == http.StatusTeapot {
				t.Errorf("a message went to another address, or without its headers: %s", m.raw)
			}
		}
		if refused := w.kubernetes.refused(); len(refused) > 0 {
			t.Errorf("the program asked for what its role does not allow: %q", refused)
		}
	})
}

func (w *world) begin() { go w.program.run(w.Context()) }

func (w *world) pass(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// wire carries a request to a handler in this process, because the clock of a test stands still while somebody waits for a real network.
type wire struct{ to http.Handler }

func (w wire) RoundTrip(r *http.Request) (*http.Response, error) {
	body, sink := io.Pipe()
	a := &answer{header: http.Header{}, sink: sink, begun: make(chan struct{})}
	stop := context.AfterFunc(r.Context(), func() { _ = sink.CloseWithError(r.Context().Err()) })
	go func() {
		defer stop()
		w.to.ServeHTTP(a, r)
		a.WriteHeader(http.StatusOK)
		_ = sink.Close()
	}()
	select {
	case <-a.begun:
		return &http.Response{StatusCode: a.status, Header: a.header, Body: body, Request: r}, nil
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

type answer struct {
	header http.Header
	sink   *io.PipeWriter
	once   sync.Once
	begun  chan struct{}
	status int
}

func (a *answer) Header() http.Header { return a.header }

func (a *answer) WriteHeader(status int) {
	a.once.Do(func() {
		a.status = status
		close(a.begun)
	})
}

func (a *answer) Write(p []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.sink.Write(p)
}

// told is a service as Lightpager last heard of it.
type told struct {
	at      time.Time
	service runs.Service
}

type message struct {
	at     time.Time
	report runs.Report
	raw    string
	status int
}

// fakeLightpager takes the messages of the program and remembers them as the store does.
type fakeLightpager struct {
	mu sync.Mutex
	// answer chooses the number for a message, the first of which is number 0. Zero leaves the program without an answer.
	answer   func(n int, r runs.Report) int
	messages []message
	told     map[string]told
}

func (l *fakeLightpager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	status := http.StatusOK
	report, err := runs.Decode(bytes.NewReader(raw))
	l.mu.Lock()
	switch {
	case err != nil:
		status = http.StatusUnprocessableEntity
	case r.Method != http.MethodPost || r.URL.Host != "events.example.test" || r.Header.Get("Authorization") != "Bearer "+ourWord ||
		r.Header.Get("X-Lightpager-Cluster") != clusterUID || r.Header.Get("X-Lightpager-Program") != version:
		status = http.StatusTeapot
	case l.answer != nil:
		status = l.answer(len(l.messages), report)
	}
	l.messages = append(l.messages, message{at: time.Now(), report: report, raw: string(raw), status: status})
	if status == http.StatusOK {
		for _, s := range report.Services {
			l.told[s.Kind+" "+s.Place.Namespace+"/"+s.Name] = told{report.At, s}
		}
		if !report.WholeSince.IsZero() {
			maps.DeleteFunc(l.told, func(_ string, s told) bool {
				return s.at.Before(report.WholeSince) && !slices.ContainsFunc(report.Trouble, func(t runs.Trouble) bool { return t.Kind == "" || t.Kind == s.service.Kind })
			})
		}
	}
	l.mu.Unlock()
	if status == 0 {
		<-r.Context().Done()
		return
	}
	w.Header().Set("Location", "https://elsewhere.example.test/")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, planted)
}

// sent returns the messages from number n on.
func (l *fakeLightpager) sent(n int) []message {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.messages[min(n, len(l.messages)):])
}

func (l *fakeLightpager) everything() string {
	var all strings.Builder
	for _, m := range l.sent(0) {
		all.WriteString(m.raw + "\n")
	}
	return all.String()
}

// says returns what Lightpager knows of a service: each version by its tag, or by its id when it has no image, with its state, its pods and the time since
// the start of the test at which it began to run. A service that has ended is nothing, and one that is gone has no version until then.
func (w *world) says(service string) string {
	w.lightpager.mu.Lock()
	defer w.lightpager.mu.Unlock()
	known, ok := w.lightpager.told[service]
	if !ok {
		return "nothing"
	}
	if len(known.service.Versions) == 0 {
		return "no version"
	}
	var all []string
	for _, v := range known.service.Versions {
		title := v.ID
		if len(v.Images) > 0 {
			title = v.Images[0].Ref[strings.LastIndexByte(v.Images[0].Ref, ':')+1:]
		}
		text := fmt.Sprintf("%s %s %d/%d", title, v.State, v.Ready, v.Copies)
		if !v.Since.IsZero() {
			text += " since " + v.Since.Sub(w.began).Round(time.Second).String()
		}
		all = append(all, text)
	}
	return strings.Join(all, ", ")
}

// fakeKubernetes answers like the API server: with tables, in pages, with a stream of changes, and only what the role allows.
type fakeKubernetes struct {
	t       *testing.T
	columns map[string][]string

	mu       sync.Mutex
	rules    []rule
	moment   int
	objects  map[string]map[string]object // by list, and by namespace and name
	changes  []change
	wake     chan struct{}
	requests []string
	denied   []string
	// broken are the numbers with which the next requests for a list are refused.
	broken map[string][]int
}

type object struct {
	namespace string
	cells     []any
	metadata  map[string]any
}

type change struct {
	moment int
	text   string
}

type rule struct {
	APIGroups     []string `yaml:"apiGroups"`
	Resources     []string `yaml:"resources"`
	ResourceNames []string `yaml:"resourceNames"`
	Verbs         []string `yaml:"verbs"`
}

// newFakeKubernetes allows exactly what the page of Lightpager shows to a customer. The chart has the same role, which a test of the chart proves.
func newFakeKubernetes(t *testing.T) *fakeKubernetes {
	t.Helper()
	raw, err := os.ReadFile(rights)
	if err != nil {
		t.Fatal(err)
	}
	var role struct {
		Rules []rule `yaml:"rules"`
	}
	if err := yaml.Unmarshal(raw, &role); err != nil || len(role.Rules) == 0 {
		t.Fatalf("the role has %d rules, %v", len(role.Rules), err)
	}
	return &fakeKubernetes{
		t: t, rules: role.Rules, objects: map[string]map[string]object{}, broken: map[string][]int{}, wake: make(chan struct{}), moment: 100,
		columns: map[string][]string{
			"replicasets":  {"Name", "Desired", "Current", "Ready", "Age", "Containers", "Images", "Selector"},
			"statefulsets": {"Name", "Ready", "Age", "Containers", "Images"},
			"daemonsets":   {"Name", "Desired", "Current", "Ready", "Up-to-date", "Available", "Node Selector", "Age", "Containers", "Images", "Selector"},
			"cronjobs":     {"Name", "Schedule", "Timezone", "Suspend", "Active", "Last Schedule", "Age", "Containers", "Images", "Selector"},
			"jobs":         {"Name", "Status", "Completions", "Duration", "Age", "Containers", "Images", "Selector"},
			"namespaces":   {"Name", "Status", "Age"},
		},
	}
}

// put makes or changes an object. Its cells stand in the order of the columns.
func (k *fakeKubernetes) put(list, namespace string, metadata map[string]any, cells ...any) {
	k.mu.Lock()
	defer k.mu.Unlock()
	name, _ := cells[0].(string)
	all := k.objects[list]
	if all == nil {
		all = map[string]object{}
		k.objects[list] = all
	}
	whole := map[string]any{
		"name": name, "namespace": namespace, "uid": "uid-" + strconv.Itoa(k.moment), "creationTimestamp": time.Now().UTC().Format(time.RFC3339),
		"managedFields": []any{map[string]any{"manager": planted}},
	}
	word := "ADDED"
	if before, known := all[namespace+"/"+name]; known {
		word = "MODIFIED"
		whole["uid"], whole["creationTimestamp"] = before.metadata["uid"], before.metadata["creationTimestamp"]
	}
	annotations := map[string]any{"kubectl.kubernetes.io/last-applied-configuration": `{"env":"` + planted + `"}`, "kubernetes.io/change-cause": planted}
	if given, ok := metadata["annotations"].(map[string]any); ok {
		maps.Copy(annotations, given)
	}
	maps.Copy(whole, metadata)
	whole["annotations"] = annotations
	o := object{namespace: namespace, cells: cells, metadata: whole}
	all[namespace+"/"+name] = o
	k.happens(list, word, o)
}

func (k *fakeKubernetes) remove(list, namespace, name string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	o := k.objects[list][namespace+"/"+name]
	delete(k.objects[list], namespace+"/"+name)
	k.happens(list, "DELETED", o)
}

func (k *fakeKubernetes) happens(list, word string, o object) {
	k.moment++
	if list == "replicasets" {
		k.say(encode(k.t, struct {
			Type   string `json:"type"`
			Object any    `json:"object"`
		}{word, k.table(list, []object{o}, "", true, false)}))
	}
}

// interject brings something into the stream of changes that belongs to no change of the fake.
func (k *fakeKubernetes) interject(text string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.moment++
	k.say(text)
}

func (k *fakeKubernetes) say(text string) {
	k.changes = append(k.changes, change{k.moment, text})
	close(k.wake)
	k.wake = make(chan struct{})
}

func (k *fakeKubernetes) refused() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.denied)
}

// asked counts the requests whose text begins with something.
func (k *fakeKubernetes) asked(beginning string) (n int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, r := range k.requests {
		if strings.HasPrefix(r, beginning) {
			n++
		}
	}
	return n
}

// table is what the server sends for a list, with its fields in the order of the server.
func (k *fakeKubernetes) table(list string, objects []object, next string, withMetadata, withColumns bool) any {
	type column struct {
		Name        string `json:"name"`
		Type        string `json:"type"`
		Description string `json:"description"`
	}
	type tableRow struct {
		Cells  []any `json:"cells"`
		Object any   `json:"object"`
	}
	type listHead struct {
		ResourceVersion string `json:"resourceVersion"`
		Continue        string `json:"continue,omitempty"`
	}
	type whole struct {
		Kind       string     `json:"kind"`
		APIVersion string     `json:"apiVersion"`
		Metadata   listHead   `json:"metadata"`
		Columns    []column   `json:"columnDefinitions"`
		Rows       []tableRow `json:"rows"`
	}
	out := whole{Kind: "Table", APIVersion: "meta.k8s.io/v1", Metadata: listHead{strconv.Itoa(k.moment), next}, Rows: []tableRow{}}
	if withColumns {
		for _, name := range k.columns[list] {
			out.Columns = append(out.Columns, column{name, "string", planted})
		}
	}
	for _, o := range objects {
		r := tableRow{Cells: o.cells}
		if withMetadata {
			r.Object = map[string]any{"kind": "PartialObjectMetadata", "apiVersion": "meta.k8s.io/v1", "metadata": o.metadata}
		}
		out.Rows = append(out.Rows, r)
	}
	return out
}

// edit changes the cluster while the program asks it.
func (k *fakeKubernetes) edit(change func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	change()
}

func (k *fakeKubernetes) allows(verb, group, resource, name string) bool {
	return slices.ContainsFunc(k.rules, func(r rule) bool {
		return slices.Contains(r.APIGroups, group) && slices.Contains(r.Resources, resource) && slices.Contains(r.Verbs, verb) &&
			(len(r.ResourceNames) == 0 || slices.Contains(r.ResourceNames, name))
	})
}

func (k *fakeKubernetes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int) {
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"%s","code":%d}`, planted, status)
	}
	query := r.URL.Query()
	group, list, namespace, name, verb := "", "", "", "", "list"
	switch p := strings.Split(strings.Trim(r.URL.Path, "/"), "/"); {
	case len(p) == 4 && p[0] == "api" && p[2] == "namespaces":
		list, name, verb = "namespaces", p[3], "get"
	case len(p) == 4 && p[0] == "apis":
		group, list = p[1], p[3]
	case len(p) == 6 && p[0] == "apis" && p[3] == "namespaces":
		group, list, namespace = p[1], p[5], p[4]
	}
	if query.Get("watch") != "" {
		verb = "watch"
	}
	k.mu.Lock()
	k.requests = append(k.requests, verb+" "+list+" "+namespace+" "+query.Get("includeObject")+" "+query.Get("limit"))
	broken := k.broken[list]
	if len(broken) > 0 {
		k.broken[list] = broken[1:]
	}
	allowed := k.allows(verb, group, list, name)
	if !allowed {
		k.denied = append(k.denied, verb+" "+r.URL.Path)
	}
	k.mu.Unlock()
	switch {
	case r.Header.Get("Accept") != asTable || r.Header.Get("Authorization") != "Bearer "+podWord || r.Method != http.MethodGet:
		k.t.Errorf("the program asked with %s, accepts %q and has the token %q", r.Method, r.Header.Get("Accept"), r.Header.Get("Authorization"))
		refuse(http.StatusUnauthorized)
	case group != "" && list != "replicasets" && query.Get("includeObject") != "None" && query.Get("limit") != "1":
		k.t.Errorf("the program asked for the %s with their metadata, which can hold environment values", list)
		refuse(http.StatusUnauthorized)
	case !allowed:
		refuse(http.StatusForbidden)
	case len(broken) > 0:
		refuse(broken[0])
	case verb == "get":
		k.mu.Lock()
		text := encode(k.t, k.table(list, []object{{cells: []any{name, "Active", "41d"}, metadata: map[string]any{
			"name": name, "uid": clusterUID, "annotations": map[string]any{"note": planted},
		}}}, "", true, true))
		k.mu.Unlock()
		_, _ = io.WriteString(w, text)
	case verb == "watch":
		k.stream(w, r)
	default:
		page := k.page(list, namespace, query.Get("includeObject") != "None", query.Get("limit"), query.Get("continue"), query.Get("fieldSelector"))
		_, _ = io.WriteString(w, page) //nolint:gosec // No browser reads it.
	}
}

func (k *fakeKubernetes) page(list, namespace string, withMetadata bool, limit, from, selector string) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var found []object
	for _, key := range slices.Sorted(maps.Keys(k.objects[list])) {
		o := k.objects[list][key]
		if (namespace == "" || o.namespace == namespace) && !slices.Contains(strings.Split(selector, ","), "metadata.namespace!="+o.namespace) {
			found = append(found, o)
		}
	}
	size, _ := strconv.Atoi(limit)
	start, _ := strconv.Atoi(from)
	end, next := start+size, ""
	if size == 0 || end >= len(found) {
		end = len(found)
	} else {
		next = strconv.Itoa(end)
	}
	return encode(k.t, k.table(list, found[start:end], next, withMetadata, true))
}

func (k *fakeKubernetes) stream(w http.ResponseWriter, r *http.Request) {
	seen, _ := strconv.Atoi(r.URL.Query().Get("resourceVersion"))
	seconds, _ := strconv.Atoi(r.URL.Query().Get("timeoutSeconds"))
	end := time.After(time.Duration(seconds) * time.Second)
	w.WriteHeader(http.StatusOK)
	for {
		k.mu.Lock()
		changes, wake := slices.Clone(k.changes), k.wake
		k.mu.Unlock()
		for _, c := range changes {
			if c.moment > seen {
				if _, err := io.WriteString(w, c.text+"\n"); err != nil {
					return
				}
				seen = c.moment
			}
		}
		select {
		case <-wake:
		case <-end:
			return
		case <-r.Context().Done():
			return
		}
	}
}

func encode(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Error(err)
	}
	return string(raw)
}
