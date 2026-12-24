package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// set is a replica set. Its numbers are those that the real server gave in the try of 23 December 2026, with 1.36.1 and one deployment of three pods.
type set struct {
	owner, kind, tag string
	revision         int
	// history are the earlier numbers of a set that somebody went back to.
	history       string
	wanted, ready int
	labels        map[string]any
	pipeline      string
}

// replicaSet puts a set of the namespace shop into the cluster. The tag of its image stands for its hash.
func (w *world) replicaSet(s set) {
	prefix := "deployment.kubernetes.io/"
	if s.kind == "" {
		s.kind = "Deployment"
	}
	if s.kind == "Rollout" {
		prefix = "rollout.argoproj.io/"
	}
	annotations := map[string]any{prefix + "revision": strconv.Itoa(s.revision), prefix + "desired-replicas": strconv.Itoa(s.wanted)}
	if s.history != "" {
		annotations[prefix+"revision-history"] = s.history
	}
	if s.pipeline != "" {
		annotations["actions.github.com/k8s-deploy"] = s.pipeline
	}
	w.kubernetes.put("replicasets", "shop", map[string]any{
		"annotations": annotations, "labels": s.labels,
		"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": s.kind, "name": s.owner, "uid": "o", "controller": true}},
	}, s.owner+"-"+s.tag, max(s.ready, 1), s.ready, s.ready, "41s", "app", "registry.example/shop/"+s.owner+":"+s.tag, "app="+s.owner+",note="+planted)
}

func TestLightpagerKnowsWhichVersionsOfADeploymentRun(t *testing.T) {
	inWorld(t, func(w *world) {
		// step changes some sets, one after the other as the controller does, and then compares what Lightpager has heard five seconds later.
		step := func(name, service, want string, sets ...set) {
			w.Helper()
			for _, s := range sets {
				w.replicaSet(s)
			}
			w.pass(5 * time.Second)
			if got := w.says(service); got != want {
				w.Errorf("%s:\n got %s\nwant %s", name, got, want)
			}
		}
		api := func(tag string, revision int, history string, wanted, ready int) set {
			return set{owner: "api", tag: tag, revision: revision, history: history, wanted: wanted, ready: ready}
		}
		const service = "deployment shop/api"
		w.replicaSet(api("v0", 1, "", 3, 0))
		w.replicaSet(api("v1", 2, "", 3, 3))
		w.begin()
		w.pass(50 * time.Second)
		step("it ran before the program did, so nobody knows since when", service, "v1 runs 3/3, v0 earlier 0/3")
		step("a new version has no ready pod yet", service, "v2 starting 0/3, v1 runs 3/3, v0 earlier 0/3", api("v2", 3, "", 3, 0))
		step("both answer", service, "v2 runs 1/3 since 1m0s, v1 runs 2/3, v0 earlier 0/3", api("v2", 3, "", 3, 1), api("v1", 2, "", 3, 2))
		step("the new version has taken over", service, "v2 runs 3/3 since 1m0s, v1 earlier 0/3, v0 earlier 0/3", api("v2", 3, "", 3, 3), api("v1", 2, "", 3, 0))
		step("none of its pods is ready for a while", service, "v2 starting 0/3 since 1m0s, v1 earlier 0/3, v0 earlier 0/3", api("v2", 3, "", 3, 0))
		step("it is back, and it did not begin anew", service, "v2 runs 3/3 since 1m0s, v1 earlier 0/3, v0 earlier 0/3", api("v2", 3, "", 3, 3))
		step("a version that cannot start", service, "v3 starting 0/3, v2 runs 3/3 since 1m0s, v1 earlier 0/3, v0 earlier 0/3", api("v3", 4, "", 3, 0))
		step("somebody goes back, and the old version never stopped", service, "v2 runs 3/3 since 1m0s, v3 failed 0/3, v1 earlier 0/3, v0 earlier 0/3", api("v2", 5, "3", 3, 3))
		step("a restart with the same image", service, "v4 runs 3/3 since 1m30s, v2 earlier 0/3 since 1m0s, v3 failed 0/3, v1 earlier 0/3, v0 earlier 0/3",
			api("v4", 6, "", 3, 0), api("v4", 6, "", 3, 3), api("v2", 5, "3", 3, 0))
		step("the old pods are stopped first, and the new version cannot start", service,
			"v5 starting 0/3, v4 earlier 0/3 since 1m30s, v2 earlier 0/3 since 1m0s, v3 failed 0/3, v1 earlier 0/3, v0 earlier 0/3", api("v4", 6, "", 3, 0), api("v5", 7, "", 3, 0))
		step("switched off", service, "v5 starting 0/0, v4 earlier 0/0 since 1m30s, v2 earlier 0/0 since 1m0s, v3 failed 0/0, v1 earlier 0/0, v0 earlier 0/0", api("v5", 7, "", 0, 0))
		step("back to a version that ran before", service, "v2 starting 0/3, v5 failed 0/3, v4 earlier 0/3 since 1m30s, v3 failed 0/3, v1 earlier 0/3, v0 earlier 0/3", api("v2", 8, "3,5", 3, 0))
		step("it begins anew", service, "v2 runs 3/3 since 1m50s, v5 failed 0/3, v4 earlier 0/3 since 1m30s, v3 failed 0/3, v1 earlier 0/3, v0 earlier 0/3", api("v2", 8, "3,5", 3, 3))
		w.kubernetes.remove("replicasets", "shop", "api-v0")
		step("Kubernetes keeps only so many", service, "v2 runs 3/3 since 1m50s, v5 failed 0/3, v4 earlier 0/3 since 1m30s, v3 failed 0/3, v1 earlier 0/3", api("v2", 8, "3,5", 3, 3))

		canary := func(tag string, revision, ready int) set {
			return set{owner: "web", kind: "Rollout", tag: tag, revision: revision, history: strconv.Itoa(revision), wanted: 5, ready: ready}
		}
		step("a rollout of Argo keeps two versions", "rollout shop/web", "r2 runs 2/5 since 2m0s, r1 runs 3/5 since 2m0s", canary("r1", 1, 0), canary("r1", 1, 3), canary("r2", 2, 0), canary("r2", 2, 2))
	})
}

func TestTheProgramSaysNothingOfATimeThatItHasNotWatched(t *testing.T) {
	inWorld(t, func(w *world) {
		put := func(owner, tag string, revision, ready int) {
			w.replicaSet(set{owner: owner, tag: tag, revision: revision, wanted: 3, ready: ready})
		}
		put("api", "a1", 1, 3)
		put("web", "w1", 1, 3)
		w.begin()
		w.pass(2 * time.Minute)
		put("api", "a2", 2, 0)
		put("web", "w2", 2, 0)
		w.pass(10 * time.Second)

		w.kubernetes.broken["replicasets"] = []int{http.StatusServiceUnavailable, http.StatusServiceUnavailable}
		w.kubernetes.interject(`{"type":"ERROR","object":{"kind":"Status"}}`)
		w.pass(time.Second / 2)
		put("api", "a2", 2, 3) // It runs for a moment while the stream is broken.
		put("api", "a2", 2, 0)
		w.pass(20 * time.Second)
		put("api", "a2", 2, 3)
		put("web", "w3", 3, 0)
		w.pass(5 * time.Second)
		for service, want := range map[string]string{
			"deployment shop/api": "a2 runs 3/3, a1 runs 3/3",                     // It can have begun earlier than now.
			"deployment shop/web": "w3 starting 0/3, w2 earlier 0/3, w1 runs 3/3", // It can have run, so it has not failed for sure.
		} {
			if got := w.says(service); got != want {
				w.Errorf("%s: %s, want %s", service, got, want)
			}
		}
	})
}

func TestWhenAVersionWasWantedAndWhatStandsBesideIt(t *testing.T) {
	inWorld(t, func(w *world) {
		const sha = "3f9c2ab41d07e5b8c6a90f1e2d3c4b5a69788796"
		run := fmt.Sprintf(`{"repository":"acme/shop","commit":"%s","createdBy":"%s","runUri":"%s"}`, sha, planted, planted)
		version := map[string]any{"app.kubernetes.io/version": "1.4.2", "tags.datadoghq.com/version": "6ed549e"}
		w.replicaSet(set{owner: "api", tag: "a1", revision: 1, wanted: 1, ready: 1, pipeline: run, labels: version})
		w.replicaSet(set{owner: "web", tag: "w1", revision: 4, history: "2", wanted: 1, ready: 1, labels: version})
		w.replicaSet(set{owner: "old", tag: "o1", revision: 1, wanted: 1, ready: 1, labels: map[string]any{"app.kubernetes.io/version": "20261224"}, pipeline: `{"repository":"` + planted + `"}`})
		// Argo notes the present number in the history when only an annotation has changed.
		w.replicaSet(set{owner: "pay", kind: "Rollout", tag: "p1", revision: 3, history: "3", wanted: 1, ready: 1})
		w.begin()
		w.pass(3 * time.Minute)
		for service, want := range map[string]string{
			"deployment shop/api": "wanted 0s, pipeline acme/shop " + sha,
			"deployment shop/web": "wanted unknown, label  6ed549e",
			"deployment shop/old": "wanted 0s",
			"rollout shop/pay":    "wanted 0s",
		} {
			v := w.lightpager.told[service].service.Versions
			if len(v) != 1 {
				w.Errorf("%s has the versions %+v, want one", service, v)
				continue
			}
			got := "wanted unknown"
			if !v[0].Wanted.IsZero() {
				got = "wanted " + v[0].Wanted.Sub(w.began).String()
			}
			if s := v[0].Said; s != nil {
				got += ", " + string(s.By) + " " + s.Repository + " " + s.Commit
			}
			if got != want {
				w.Errorf("%s: %s, want %s", service, got, want)
			}
		}
	})
}

// The four other kinds have no list of their versions. Each question comes a minute after the last one.
func TestLightpagerKnowsWhichVersionsOfTheOtherWorkloadsMayRun(t *testing.T) {
	inWorld(t, func(w *world) {
		stateful := func(name, ready, tag string) {
			w.kubernetes.put("statefulsets", "data", nil, name, ready, "41d", "db,log", "registry.example/db:"+tag+",registry.example/log:3")
		}
		daemon := func(name string, wanted, ready, updated int, tag string) {
			w.kubernetes.put("daemonsets", "shop", nil, name, wanted, wanted, ready, updated, ready, planted, "41d", "app", "registry.example/agent:"+tag, planted)
		}
		job := func(name, status string) {
			w.kubernetes.put("jobs", "shop", nil, name, status, "0/1", "5s", "41d", "app", "registry.example/"+name+":j1", planted)
		}
		check := func(name string, wants map[string]string) {
			w.Helper()
			for service, want := range wants {
				if got := w.says(service); got != want {
					w.Errorf("%s: %s is\n     %s\nwant %s", name, service, got, want)
				}
			}
		}
		const db, cache, ds, cron, migrate = "stateful_set data/orders-db", "stateful_set data/cache", "daemon_set shop/agent", "cron_job shop/nightly", "job shop/db-migrate-42"
		stateful("orders-db", "3/3", "a")
		stateful("cache", "1/1", "a")
		daemon("agent", 5, 5, 5, "a")
		daemon("late", 4, 4, 1, "b")
		w.nightly("False", "n1")
		job("db-migrate-42", "Running")
		job("build-index", "Complete")
		job("nightly-29470260", "Failed")
		job("thumbnail-7x2kq", "Running")
		w.replicaSet(set{owner: "api", tag: "a1", revision: 1, wanted: 1, ready: 1})
		w.begin()
		w.pass(70 * time.Second)
		check("they ran before the program did, so nobody knows since when", map[string]string{
			db: "a runs 3/3", cache: "a runs 1/1", ds: "a runs 5/5", cron: "n1 runs 0/0", migrate: "j1 runs 1/1", "daemon_set shop/late": "b runs 1/4, unknown runs 0/0",
			"job shop/build-index": "j1 earlier 0/0", "job shop/nightly-29470260": "nothing", "job shop/thumbnail-7x2kq": "nothing",
		})

		stateful("orders-db", "3/3", "b")
		stateful("cache", "1/1", "b")
		daemon("agent", 5, 5, 5, "b")
		w.nightly("True", "n1")
		job("db-migrate-42", "Failed")
		w.pass(time.Minute)
		check("a new image, and the counts are still those of the old one", map[string]string{
			db: "b runs 0/3 since 2m0s, a runs 0/0", cache: "b runs 0/1 since 2m0s, a runs 0/0", ds: "b starting 0/5, a runs 0/0", cron: "n1 starting 0/0", migrate: "j1 failed 0/1",
		})
		stateful("orders-db", "2/3", "b")
		stateful("cache", "1/1", "a")
		daemon("agent", 5, 4, 2, "b")
		daemon("new", 4, 1, 2, "c")
		w.nightly("False", "n2")
		w.pass(time.Minute)
		check("the pods change one after the other, and nobody knows which pods of a stateful set are new", map[string]string{
			db: "b runs 0/3 since 2m0s, a runs 0/0", ds: "b runs 1/5 since 3m0s, a runs 0/0", cron: "n2 runs 0/0 since 3m0s",
			cache:                 "a runs 0/1, b runs 0/0 since 2m0s", // Somebody went back, and the pod of the old version may never have stopped.
			"daemon_set shop/new": "c runs 1/4 since 3m0s",             // It did not exist a minute ago, so it has no older version.
		})
		stateful("orders-db", "0/3", "b")
		daemon("agent", 5, 4, 5, "b")
		w.pass(time.Minute)
		check("nothing of the database is ready, and one machine is broken", map[string]string{db: "b starting 0/3 since 2m0s, a earlier 0/0", ds: "b runs 4/5 since 3m0s"})
		stateful("orders-db", "3/3", "b")
		w.pass(9 * time.Minute)
		check("the database can still have an old pod", map[string]string{db: "b runs 0/3 since 2m0s, a runs 0/0"})
		w.pass(3 * time.Minute)
		check("it has none any more", map[string]string{db: "b runs 3/3 since 2m0s"})
		w.kubernetes.remove("statefulsets", "data", "orders-db")
		w.pass(time.Minute)
		check("somebody has deleted it", map[string]string{db: "no version"})
		w.pass(31 * time.Minute)
		check("a whole report has ended it", map[string]string{db: "nothing", ds: "b runs 4/5 since 3m0s"})
	})
}

// Kubernetes 1.29 and older have no column for the status of a job.
func TestAJobIsLeftOutWhereNobodyCanSayWhetherItHasEnded(t *testing.T) {
	inWorld(t, func(w *world) {
		w.kubernetes.columns["jobs"] = []string{"Name", "Completions", "Duration", "Age", "Containers", "Images", "Selector"}
		w.kubernetes.put("jobs", "shop", nil, "db-migrate", "1/1", "5s", "41d", "app", "registry.example/db-migrate:j1", planted)
		w.nightly("False", "n1")
		w.begin()
		w.pass(70 * time.Second)
		if got, cron := w.says("job shop/db-migrate"), w.says("cron_job shop/nightly"); got != "nothing" || cron != "n1 runs 0/0" {
			w.Errorf("the job is %s and the cron job %s, want only the cron job", got, cron)
		}
	})
}

// After a fault the program has nothing left with which it could compare the next answer.
func TestTheLastWorkloadOfItsKindIsGoneAlsoWhenTheQuestionBeforeHadNoAnswer(t *testing.T) {
	inWorld(t, func(w *world) {
		w.nightly("False", "n1")
		w.begin()
		w.pass(70 * time.Second)
		w.kubernetes.broken["cronjobs"] = []int{http.StatusServiceUnavailable}
		w.kubernetes.remove("cronjobs", "shop", "nightly")
		w.pass(2 * time.Minute)
		if got := w.says("cron_job shop/nightly"); got != "no version" {
			w.Errorf("the cron job that somebody has deleted is %s", got)
		}
	})
}

func TestNoEnvironmentValueComesOutWhenKubernetesSendsOne(t *testing.T) {
	inWorld(t, func(w *world) {
		w.replicaSet(set{owner: "api", tag: "v1", revision: 1, wanted: 1, ready: 1})
		w.kubernetes.put("statefulsets", "shop", nil, "orders-db", "1/1", "41d", "db", "registry.example/db:a")
		w.kubernetes.broken["replicasets"] = []int{http.StatusInternalServerError}
		w.kubernetes.broken["jobs"] = []int{http.StatusInternalServerError}
		w.kubernetes.broken["namespaces"] = []int{http.StatusInternalServerError}
		w.begin()
		w.pass(2 * time.Minute)
		if got := w.says("deployment shop/api"); got != "v1 runs 1/1" {
			w.Fatalf("after two answers with an error the version is %s", got)
		}

		// After a fault of its own the server sends the whole object, and a stream that is too old ends with an error.
		for name, text := range map[string]string{
			"a whole object": `{"type":"MODIFIED","object":{"kind":"ReplicaSet","apiVersion":"apps/v1","metadata":{"name":"api-v1"},"spec":{"template":{"spec":{"containers":[` +
				`{"name":"app","image":"registry.example/shop/api:v1","env":[{"name":"PASSWORD","value":"` + planted + `"}]}]}}}}}`,
			"an error":         `{"type":"ERROR","object":{"kind":"Status","apiVersion":"v1","message":"` + planted + `","reason":"Expired","code":410}}`,
			"something broken": `{"type":"MODIFIED","object":{"kind":"Table","rows":[{"cells":"` + planted + `"}]}}`,
			"no change at all": `"` + planted + `"`,
		} {
			w.kubernetes.interject(text)
			w.pass(2 * time.Second)
			w.replicaSet(set{owner: "api", tag: "v1", revision: 1, wanted: 1, ready: 1})
			w.kubernetes.remove("replicasets", "shop", "api-v1")
			w.replicaSet(set{owner: "api", tag: "v1", revision: 1, wanted: 2, ready: 2})
			w.pass(2 * time.Minute)
			if got := w.says("deployment shop/api"); !strings.HasPrefix(got, "v1 runs 2/2") {
				w.Errorf("after %s the version is %s, want that the program goes on", name, got)
			}
			w.kubernetes.remove("replicasets", "shop", "api-v1")
			w.replicaSet(set{owner: "api", tag: "v1", revision: 1, wanted: 1, ready: 1})
			w.pass(2 * time.Minute)
		}
	})
}
