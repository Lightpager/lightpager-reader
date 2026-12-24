package main

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/lightpager/lightpager-reader/runs"
)

func TestTheProgramTellsEverythingAtTheStartThenEachChangeAndEverythingAgainAfterHalfAnHour(t *testing.T) {
	inWorld(t, func(w *world) {
		w.replicaSet(set{owner: "api", tag: "a1", revision: 1, wanted: 3, ready: 3})
		w.replicaSet(set{owner: "web", tag: "w1", revision: 1, wanted: 1, ready: 1})
		w.begin()
		w.pass(20 * time.Second)
		first := w.lightpager.sent(0)
		if len(first) != 2 || len(first[0].report.Services) != 0 || !first[0].report.WholeSince.IsZero() {
			w.Fatalf("the first messages are %+v, want an empty one that asks whether the program may send, and then the cluster", first)
		}
		if whole := first[1].report; len(whole.Services) != 2 || whole.WholeSince.IsZero() || whole.Services[0].Place != (runs.Place{Cluster: "prod-eu", Namespace: "shop"}) {
			w.Errorf("the second message is %+v, want a whole report with both deployments", whole)
		}
		if both := `"cluster_id":"` + clusterUID + `","program":"` + version + `"`; strings.Count(w.logs.String(), both) != len(w.lightpager.sent(0)) {
			w.Errorf("the log does not hold what stands beside each message: %s", w.logs)
		}
		if !strings.Contains(w.logs.String(), first[1].raw) {
			w.Errorf("the log does not hold the message %s", first[1].raw)
		}

		changed := time.Now()
		w.replicaSet(set{owner: "api", tag: "a2", revision: 2, wanted: 3})
		w.pass(5 * time.Second)
		if sent := w.lightpager.sent(2); len(sent) != 1 || sent[0].at.Sub(changed) > 5*time.Second || len(sent[0].report.Services) != 1 || !sent[0].report.WholeSince.IsZero() {
			w.Errorf("within five seconds after a change came %+v, want one message with the one deployment that changed", sent)
		}
		w.replicaSet(set{owner: "api", tag: "a2", revision: 2, wanted: 3})
		w.pass(25 * time.Minute)
		if sent := w.lightpager.sent(3); len(sent) != 0 {
			w.Errorf("nothing changed, and Lightpager got %+v", sent)
		}

		w.kubernetes.remove("replicasets", "shop", "web-w1")
		w.pass(5 * time.Second)
		if sent := w.lightpager.sent(3); len(sent) != 1 || len(sent[0].report.Services) != 1 || !sent[0].report.WholeSince.IsZero() || w.says("deployment shop/web") != "no version" {
			w.Errorf("within five seconds after somebody has deleted a deployment came %+v, want one message that names it without a version", sent)
		}
		w.pass(10 * time.Minute)
		if sent := w.lightpager.sent(4); len(sent) != 1 || sent[0].report.WholeSince.IsZero() || w.says("deployment shop/web") != "nothing" || w.says("deployment shop/api") == "nothing" {
			w.Errorf("after half an hour came %+v, want one whole report without the deployment that is gone", sent)
		}
	})
}

func TestWhatHappensWhenLightpagerDoesNotTakeAMessage(t *testing.T) {
	const line = "lightpager:kubernetes:" + clusterUID
	for _, c := range []struct {
		name string
		// status answers every message until the minute is over in which it comes right.
		status  int
		minutes time.Duration
		// most is how many messages the program may send in that time, and within is how soon it has to notice that all is right again.
		most   int
		within time.Duration
		says   string
	}{
		{"nobody has pasted the line yet", http.StatusConflict, 10, 90, 16 * time.Second, line},
		{"the token is wrong", http.StatusUnauthorized, 60, 15, 10 * time.Minute, "install it again with a new command"},
		{"Lightpager has a fault", http.StatusInternalServerError, 60, 40, 5 * time.Minute, "has a fault"},
		{"it takes no more messages", http.StatusTooManyRequests, 60, 40, 5 * time.Minute, "no more messages"},
		{"it does not understand the program", http.StatusUnprocessableEntity, 60, 40, 5 * time.Minute, "newest one"},
		{"it sends the program elsewhere", http.StatusTemporaryRedirect, 60, 40, 5 * time.Minute, "has a fault"},
		{"no answer comes", 0, 60, 40, 5*time.Minute + postTime, "cannot be reached"},
	} {
		t.Run(c.name, func(t *testing.T) {
			inWorld(t, func(w *world) {
				right := w.began.Add(c.minutes * time.Minute)
				w.lightpager.answer = func(_ int, r runs.Report) int {
					if time.Now().Before(right) {
						if len(r.Services) > 0 {
							w.Error("the program told what runs before Lightpager took anything")
						}
						return c.status
					}
					return http.StatusOK
				}
				w.replicaSet(set{owner: "api", tag: "a1", revision: 1, wanted: 1, ready: 1})
				w.begin()
				w.pass(c.minutes*time.Minute - time.Second)
				if n := len(w.lightpager.sent(0)); n < 3 || n > c.most {
					w.Errorf("%d messages came in %s, want 3 to %d", n, c.minutes*time.Minute, c.most)
				}
				if !strings.Contains(w.logs.String(), c.says) {
					w.Errorf("the log does not say %q", c.says)
				}
				w.pass(time.Second + c.within + 10*time.Second)
				if got := w.says("deployment shop/api"); got != "a1 runs 1/1" {
					w.Errorf("%s after it came right Lightpager knows %s", c.within, got)
				}
			})
		})
	}
}

func TestALostMessageIsReplacedByAWholeReportAndNotKept(t *testing.T) {
	inWorld(t, func(w *world) {
		w.replicaSet(set{owner: "api", tag: "a1", revision: 1, wanted: 3, ready: 3})
		w.replicaSet(set{owner: "web", tag: "w1", revision: 1, wanted: 1, ready: 1})
		away := false
		w.lightpager.answer = func(int, runs.Report) int {
			if away {
				return http.StatusServiceUnavailable
			}
			return http.StatusOK
		}
		w.begin()
		w.pass(time.Minute)
		away = true
		w.replicaSet(set{owner: "api", tag: "a2", revision: 2, wanted: 3})
		w.pass(5 * time.Minute)
		w.replicaSet(set{owner: "api", tag: "a2", revision: 2, wanted: 3, ready: 3})
		w.replicaSet(set{owner: "api", tag: "a1", revision: 1, wanted: 3})
		w.pass(5 * time.Minute)
		away = false
		before := len(w.lightpager.sent(0))
		w.pass(6 * time.Minute)
		sent := w.lightpager.sent(before)
		if len(sent) != 1 || sent[0].report.WholeSince.IsZero() || len(sent[0].report.Services) != 2 {
			w.Fatalf("when Lightpager was back came %+v, want one whole report", sent)
		}
		if got := w.says("deployment shop/api"); got != "a2 runs 3/3 since 6m0s, a1 earlier 0/3" {
			w.Errorf("Lightpager knows %s, want the time at which the program saw the new version run", got)
		}
	})
}

func TestABigReportGoesOnWhereLightpagerHasPutItOff(t *testing.T) {
	inWorld(t, func(w *world) {
		const deployments = 300
		for i := range deployments {
			for v := range 10 {
				w.replicaSet(set{owner: fmt.Sprintf("service-%03d", i), tag: fmt.Sprintf("%040x", v+1), revision: v + 1, wanted: 2, ready: 2 * (v / 9)})
			}
		}
		// After the empty message and the first part, every second message comes too early.
		w.lightpager.answer = func(n int, _ runs.Report) int {
			if n > 0 && n%2 == 0 {
				return http.StatusTooManyRequests
			}
			return http.StatusOK
		}
		w.begin()
		w.pass(5 * time.Minute)
		taken, ends, putOff := 0, 0, 0
		for _, m := range w.lightpager.sent(1) {
			if m.status != http.StatusOK {
				putOff++
				continue
			}
			taken += len(m.report.Services)
			if !m.report.WholeSince.IsZero() {
				ends++
			}
		}
		if taken != deployments || ends != 1 || putOff < 2 || len(w.lightpager.told) != deployments {
			w.Errorf("with %d messages put off, Lightpager took %d services of %d deployments in %d looks, want each one once in one look", putOff, taken, len(w.lightpager.told), ends)
		}
	})
}

func TestABigClusterComesInSeveralReportsOfWhichOnlyTheLastOneEndsTheLook(t *testing.T) {
	inWorld(t, func(w *world) {
		const deployments, versions = 300, 10
		for i := range deployments {
			for v := range versions {
				ready := 0
				if v == versions-1 {
					ready = 2
				}
				w.replicaSet(set{owner: fmt.Sprintf("service-%03d", i), tag: fmt.Sprintf("%040x", v+1), revision: v + 1, wanted: 2, ready: ready})
			}
		}
		w.begin()
		w.pass(3 * time.Minute)
		sent := w.lightpager.sent(1)
		if len(sent) < 3 || len(w.lightpager.told) != deployments {
			w.Fatalf("%d deployments came in %d messages, want %d in several", len(w.lightpager.told), len(sent), deployments)
		}
		for i, m := range sent {
			if last := i == len(sent)-1; m.report.WholeSince.IsZero() == last || (m.report.Named == deployments) != last || len(m.raw) > runs.MaxBytes {
				w.Errorf("message %d of %d has %d bytes, ends the look at %v and says that it named %d", i, len(sent), len(m.raw), m.report.WholeSince, m.report.Named)
			}
			if i > 0 && m.at.Sub(sent[i-1].at) < between {
				w.Errorf("message %d came %s after the one before, and Lightpager takes 30 a minute", i, m.at.Sub(sent[i-1].at))
			}
		}
		if got := len(w.lightpager.told["deployment shop/service-007"].service.Versions); got != versions {
			w.Errorf("a deployment came with %d versions, want %d", got, versions)
		}
		if n := w.kubernetes.asked("list replicasets"); n != 6 {
			w.Errorf("3,000 replica sets were read in %d pages, want 6 of 500", n)
		}
	})
}

// A cluster with many namespaces must not be asked for each of them once a minute.
func TestOnlyTheNamespacesThatCanHaveChangedAreAsked(t *testing.T) {
	inWorld(t, func(w *world) {
		put := func(namespace, name, ready string) {
			w.kubernetes.put("statefulsets", namespace, nil, name, ready, "41d", "db", "registry.example/db:a")
		}
		for i := range 40 {
			put(fmt.Sprintf("customer-%02d", i), "postgres", "1/1")
		}
		put("queues", "rabbit", "3/3")
		w.replicaSet(set{owner: "api", tag: "a1", revision: 1, wanted: 1, ready: 1})
		w.begin()
		w.pass(5*time.Minute + 10*time.Second)
		if len(w.lightpager.told) != 42 {
			w.Fatalf("Lightpager knows %d workloads, want the 41 databases and the deployment", len(w.lightpager.told))
		}
		asked := w.kubernetes.asked("list statefulsets")
		put("queues", "rabbit", "2/3")
		w.pass(time.Minute)
		if n := w.kubernetes.asked("list statefulsets") - asked; n != 2 || w.says("stateful_set queues/rabbit") != "a runs 2/3" {
			w.Errorf("one change took %d questions, want one for the cluster and one for its namespace, and Lightpager knows %s", n, w.says("stateful_set queues/rabbit"))
		}
		put("new", "postgres", "1/1")
		w.pass(time.Minute)
		if got := w.says("stateful_set new/postgres"); got != "a runs 1/1 since 7m0s" {
			w.Errorf("a workload in a namespace that nobody knew is %s", got)
		}
	})
}

// nightly puts a cron job into the namespace shop.
func (w *world) nightly(suspended, tag string) {
	w.kubernetes.put("cronjobs", "shop", nil, "nightly", "0 2 * * *", "<none>", suspended, 0, "3h", "41d", "app", "registry.example/nightly:"+tag, planted)
}

func TestARoleWithoutARightTakesOnlyThatListAway(t *testing.T) {
	inWorld(t, func(w *world) {
		w.replicaSet(set{owner: "api", tag: "a1", revision: 1, wanted: 1, ready: 1})
		w.replicaSet(set{owner: "web", tag: "w1", revision: 1, wanted: 1, ready: 1})
		w.nightly("False", "n1")
		w.begin()
		w.pass(90 * time.Second)
		w.kubernetes.rules = slices.DeleteFunc(w.kubernetes.rules, func(r rule) bool { return r.APIGroups[0] == "batch" })
		w.kubernetes.remove("replicasets", "shop", "web-w1")
		w.pass(31 * time.Minute)
		sent := w.lightpager.sent(0)
		last, cluster := sent[len(sent)-1].report, runs.Place{Cluster: "prod-eu"}
		if want := []runs.Trouble{{Place: cluster, Kind: "cron_job", Why: runs.NoRight}, {Place: cluster, Kind: "job", Why: runs.NoRight}}; last.WholeSince.IsZero() || !slices.Equal(last.Trouble, want) {
			w.Errorf("the last report is %+v, want a whole one with the troubles %+v", last, want)
		}
		for service, want := range map[string]string{"deployment shop/api": "a1 runs 1/1", "deployment shop/web": "nothing", "cron_job shop/nightly": "n1 runs 0/0"} {
			if got := w.says(service); got != want {
				w.Errorf("%s is %s, want %s", service, got, want)
			}
		}
		if n := strings.Count(w.logs.String(), "lacks the right"); n != 2 {
			w.Errorf("the log names the missing rights %d times, want once for each list", n)
		}
		w.kubernetes.edit(func() { w.kubernetes.denied = nil }) // The refusals are what this test is about.
	})
}

func TestARightThatWasAwayForAMinuteMakesNoVersionNew(t *testing.T) {
	inWorld(t, func(w *world) {
		w.nightly("False", "n1")
		w.begin()
		w.pass(70 * time.Second)
		allowed := w.kubernetes.rules
		w.kubernetes.edit(func() { w.kubernetes.rules = nil })
		w.pass(time.Minute)
		w.kubernetes.edit(func() { w.kubernetes.rules = allowed })
		w.pass(time.Minute)
		if got := w.says("cron_job shop/nightly"); got != "n1 runs 0/0" {
			w.Errorf("after the right is back the cron job is %s, want no time, because it ran before the program did", got)
		}
		w.kubernetes.edit(func() { w.kubernetes.denied = nil })
	})
}

// Lightpager fills in this plain file for Argo CD and Flux, and a test of the chart proves that the chart makes the same objects.
func TestTheProgramStartsWithTheSettingsOfTheChart(t *testing.T) {
	raw, err := os.ReadFile("testdata/kubernetes-file.txt")
	if err != nil {
		t.Fatal(err)
	}
	filled := strings.NewReplacer("<workspace>", `"Fernhill & Sons"`, "<cluster>", `"prod-eu"`, "<address>", `"https://events.example.test/v1/runs/kubernetes/7f3a"`,
		"<image>", `"registry.example/lightpager-reader"`).Replace(string(raw))
	env := map[string]string{"KUBERNETES_SERVICE_HOST": "fd00::1", "KUBERNETES_SERVICE_PORT": "6443"}
	for d := yaml.NewDecoder(strings.NewReader(filled)); ; {
		var object struct {
			Kind string `yaml:"kind"`
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Env []struct {
								Name  string `yaml:"name"`
								Value string `yaml:"value"`
							} `yaml:"env"`
						} `yaml:"containers"`
					} `yaml:"spec"`
				} `yaml:"template"`
			} `yaml:"spec"`
		}
		if d.Decode(&object) != nil {
			break
		}
		for _, container := range object.Spec.Template.Spec.Containers {
			for _, e := range container.Env {
				env[e.Name] = e.Value
			}
		}
	}
	s, err := readSettings(func(name string) string { return env[name] })
	want := settings{ //nolint:gosec // They are the names of files.
		address: "https://events.example.test/v1/runs/kubernetes/7f3a", tokenFile: "/etc/lightpager/token", name: "prod-eu", workspace: "Fernhill & Sons",
		kubernetes:          "https://[fd00::1]:6443",
		kubernetesTokenFile: "/var/run/secrets/kubernetes.io/serviceaccount/token", kubernetesCAFile: "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt",
	}
	if err != nil || s != want {
		t.Errorf("the settings are %+v, %v, want %+v", s, err, want)
	}

	raw, err = os.ReadFile("chart/Chart.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"\nversion: ", "\nappVersion: "} {
		if !strings.Contains(string(raw), line+version+"\n") {
			t.Errorf("the chart has another version than the program, which is %s", version)
		}
	}

	for address, good := range map[string]bool{
		"https://events.example.test/v1": true, "http://127.0.0.1:8099/x": true, "http://localhost:8099": true, "http://[::1]:8099": true,
		"": false, "events.example.test": false, "http://events.example.test/v1": false, "http://127.0.0.1.example.test": false,
	} {
		env[addressEnv] = address
		_, err := readSettings(func(name string) string { return env[name] })
		if (err == nil) != good || err != nil && address != "" && strings.Contains(err.Error(), address) {
			t.Errorf("the address %q gives %v", address, err)
		}
	}
}

func TestAPauseGrowsAndEnds(t *testing.T) {
	for _, c := range []struct {
		status, failures int
		least, most      time.Duration
	}{
		{0, 0, 2500 * time.Millisecond, 5 * time.Second},
		{http.StatusBadGateway, 2, 10 * time.Second, 20 * time.Second},
		{http.StatusBadGateway, 1000, 150 * time.Second, 5 * time.Minute},
		{http.StatusConflict, 1000, 7500 * time.Millisecond, 15 * time.Second},
		{http.StatusUnauthorized, 0, 30 * time.Second, time.Minute},
		{http.StatusUnauthorized, 1000, 5 * time.Minute, 10 * time.Minute},
	} {
		for range 100 {
			if got := pause(c.status, c.failures); got < c.least || got > c.most {
				t.Fatalf("after %d failures with %d the pause is %s, want %s to %s", c.failures, c.status, got, c.least, c.most)
			}
		}
	}
}
