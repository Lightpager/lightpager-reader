package runs_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lightpager/lightpager-reader/runs"
)

var at = time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)

func report(services ...runs.Service) runs.Report {
	return runs.Report{Connection: "0192f3a4-0000-7000-8000-0000000000ee", At: at, Services: services}
}

func service(name string, versions ...runs.Version) runs.Service {
	return runs.Service{Key: runs.Key{Kind: "deployment", Name: name, Place: runs.Place{Cluster: "prod-eu", Namespace: "shop"}}, Versions: versions}
}

func version(id string) runs.Version {
	return runs.Version{ID: id, State: runs.Runs, Since: at, Ready: 3, Copies: 3, Images: []runs.Image{{Container: "app", Ref: "registry.example/shop/api:6ed549e"}}}
}

func encode(t *testing.T, r runs.Report) string {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// noCronJobs is a report of a cluster in which the cron jobs could not be read.
func noCronJobs() runs.Report {
	r := report(service("checkout-api", version("api-7d9f")))
	r.Trouble = []runs.Trouble{{Place: runs.Place{Cluster: "prod-eu"}, Kind: "cron_job", Why: runs.NoRight}}
	return r
}

func TestAReportComesBackAsItWasSent(t *testing.T) {
	want := encode(t, noCronJobs())
	got, err := runs.Decode(strings.NewReader(want))
	if err != nil || encode(t, got) != want {
		t.Errorf("the report came back as %s with %v, want %s", encode(t, got), err, want)
	}
}

func TestAReportWithAFieldThatWeDoNotKnowIsRefusedAndNoErrorHoldsWhatStoodThere(t *testing.T) {
	good := encode(t, noCronJobs())
	for name, body := range map[string]string{
		"a field of an image": strings.Replace(good, `"container":"app"`, `"container":"app","env":[{"name":"PASSWORD","value":"planted"}]`, 1),
		"a field of a report": strings.Replace(good, `"connection"`, `"planted":"planted","connection"`, 1),
		"something behind it": good + `{"planted":1}`,
		"another type":        strings.Replace(good, `"ready":3`, `"ready":"planted"`, 1),
		"a line break":        strings.Replace(good, `"container":"app"`, `"container":"planted\nplanted"`, 1),
		"a break in a kind":   strings.Replace(good, `"kind":"cron_job"`, `"kind":"planted\nplanted"`, 1),
		"a state of its own":  strings.Replace(good, `"state":"runs"`, `"state":"planted"`, 1),
		"no time":             strings.Replace(good, `"at":"2026-12-24T01:00:00Z"`, `"at":"0001-01-01T00:00:00Z"`, 1),
		"a trouble":           strings.Replace(good, `"at"`, `"trouble":[{"place":{},"service":"planted\n","why":"silent"}],"at"`, 1),
		"too many times":      strings.Replace(good, `"ready":3`, `"log":{"heard":[`+strings.Repeat(`"2026-12-24T01:00:00Z",`, runs.MaxHeard)+`"2026-12-24T01:00:00Z"]},"ready":3`, 1),
		"no JSON":             "planted",
	} {
		if body == good {
			t.Fatalf("%s: the body did not change", name)
		}
		_, err := runs.Decode(strings.NewReader(body))
		if err == nil || strings.Contains(err.Error(), "planted") {
			t.Errorf("%s: got %v, want a refusal that does not hold what was sent", name, err)
		}
	}
	if _, err := runs.Decode(strings.NewReader(strings.Repeat(" ", runs.MaxBytes+1))); !errors.Is(err, runs.ErrTooBig) {
		t.Errorf("a message over the limit gave %v, want ErrTooBig", err)
	}
}

func TestABigLookComesInReportsThatEachFitAndOnlyTheLastOneEndsIt(t *testing.T) {
	long := strings.Repeat("a", 900)
	var all []runs.Service
	for i := range 600 {
		v := version(strings.Repeat("v", i%7+1))
		v.Setting = long
		all = append(all, service("service-"+strings.Repeat("x", i%50)+string(rune('a'+i%26)), v))
	}
	huge := service("huge")
	for range runs.MaxVersions {
		v := version("v")
		for range runs.MaxImages {
			v.Images = append(v.Images, runs.Image{Ref: long})
		}
		huge.Versions = append(huge.Versions, v)
	}
	whole := report(append(all, huge)...)
	whole.WholeSince, whole.Trouble = at, []runs.Trouble{{Place: runs.Place{Cluster: "payroll"}, Why: runs.Closed}}

	var names []string
	parts := runs.Split(whole)
	for i, p := range parts {
		if n := len(encode(t, p)); n > runs.MaxBytes {
			t.Errorf("report %d has %d bytes, want at most %d", i, n, runs.MaxBytes)
		}
		if last := i == len(parts)-1; (p.Named == len(whole.Services)) != last || p.WholeSince.IsZero() == last || (len(p.Trouble) == 1) != last {
			t.Errorf("report %d of %d ends the look at %v with %d troubles, want that only the last one does", i, len(parts), p.WholeSince, len(p.Trouble))
		}
		for _, s := range p.Services {
			names = append(names, s.Name)
		}
	}
	if len(names) != len(whole.Services) || names[len(names)-1] != "huge" {
		t.Errorf("%d services arrived, want all %d in their order", len(names), len(whole.Services))
	}
	if last := parts[len(parts)-1].Services; len(last) == 0 || len(last[len(last)-1].Versions) == 0 || len(last[len(last)-1].Versions) == runs.MaxVersions {
		t.Error("the service that is too big for a message did not lose its oldest versions, or lost all of them")
	}
	if empty := runs.Split(runs.Report{Connection: "c", At: at, WholeSince: at}); len(empty) != 1 || empty[0].WholeSince.IsZero() {
		t.Errorf("a look that found nothing gave %+v, want one report that ends it", empty)
	}
}
