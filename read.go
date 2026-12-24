package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// replicaSets is the list from which the versions of deployments and rollouts come.
const replicaSets = "replica_set"

// source is a list of Kubernetes that the program reads. The role of the chart allows these lists and no other.
type source struct {
	name, group, plural string
	// needs are the columns without which the program would tell something wrong.
	needs []string
}

var sources = []source{
	{replicaSets, "/apis/apps/v1", "replicasets", []string{"Ready", "Containers", "Images"}},
	{statefulSet, "/apis/apps/v1", "statefulsets", []string{"Name", "Ready", "Containers", "Images"}},
	{daemonSet, "/apis/apps/v1", "daemonsets", []string{"Name", "Desired", "Ready", "Up-to-date", "Containers", "Images"}},
	{cronJob, "/apis/batch/v1", "cronjobs", []string{"Name", "Suspend", "Containers", "Images"}},
	{job, "/apis/batch/v1", "jobs", []string{"Name", "Containers", "Images"}},
}

func (s source) path(namespace string) string {
	if namespace == "" {
		return s.group + "/" + s.plural
	}
	return s.group + "/namespaces/" + url.PathEscape(namespace) + "/" + s.plural
}

// missed notes that a list could not be read. It answers whether that is new.
func (p *program) missed(s source, err error) bool {
	how := unread
	if errors.Is(err, refusal(http.StatusForbidden)) {
		how = denied
	}
	return p.cluster.read(s.name, how)
}

// followReplicaSets reads the list of all replica sets and then the stream of their changes, over and over, until the stream breaks off.
func (p *program) followReplicaSets(ctx context.Context) error {
	s := sources[0]
	k, err := p.connect()
	if err != nil {
		p.missed(s, err)
		return err
	}
	defer k.client.CloseIdleConnections()
	for unbroken := false; ; unbroken = true {
		var sets []*replicaSet
		namespaces, t := map[string]bool{}, &table{needs: s.needs}
		moment, err := k.list(ctx, s.path(""), nil, t, func(r row) {
			namespaces[r.Object.Metadata.Namespace] = true
			if set, ok := readReplicaSet(r, p.cluster.name); ok {
				sets = append(sets, set)
			}
		})
		if err != nil {
			p.missed(s, err)
			return err
		}
		p.cluster.listed(sets, namespaces, unbroken)
		p.cluster.read(s.name, known)
		began := time.Now()
		err = k.follow(ctx, s.path(""), moment, t, func(change string, r row) {
			if set, ok := readReplicaSet(r, p.cluster.name); ok {
				p.cluster.change(change, set)
			}
		})
		if err != nil || time.Since(began) < time.Minute {
			return err // A server that ends every stream at once must not be asked for the whole list all the time.
		}
	}
}

// askForParts asks for the four other kinds once a minute. After half an hour it ends and begins anew, without anything that it has remembered.
func (p *program) askForParts(ctx context.Context) error {
	select {
	case <-p.cluster.begun:
	case <-ctx.Done():
		return nil
	}
	k, err := p.connect()
	if err != nil {
		return err
	}
	defer k.client.CloseIdleConnections()
	a := &asker{cluster: p.cluster, kubernetes: k, places: map[string]map[string][]line{}, found: map[string]bool{}}
	for end := time.Now().Add(streamTime); time.Now().Before(end); {
		failed, parts := 0, sources[1:]
		for _, s := range parts {
			if err = a.ask(ctx, s); err == nil {
				p.cluster.settleParts(s.name)
				p.cluster.read(s.name, known)
				continue
			}
			delete(a.places, s.name)
			if failed++; p.missed(s, err) && ctx.Err() == nil {
				p.log.WarnContext(ctx, "a list of Kubernetes cannot be read", slog.String("list", s.plural), slog.Any("error", err))
			}
		}
		if failed == len(parts) {
			return err
		}
		if !sleep(ctx, time.Minute) {
			return nil
		}
	}
	return nil
}

// asker asks for the lists of the four other kinds. They come without their metadata, which can hold the applied file with environment values. Then they do
// not say in which namespace a row is, so each namespace has to be asked by itself.
type asker struct {
	cluster    *cluster
	kubernetes *kubernetes
	// places are the rows of each list by namespace.
	places map[string]map[string][]line
	// found are the namespaces without a replica set.
	found map[string]bool
}

func (a *asker) list(ctx context.Context, s source, namespace string) (lines []line, err error) {
	_, err = a.kubernetes.list(ctx, s.path(namespace), url.Values{"includeObject": {"None"}}, &table{needs: s.needs}, func(r row) {
		l := readLine(s.name, r)
		if s.name == job && (l.word == "" || oneOff(l.name)) {
			return // Before 1.30 Kubernetes does not say whether a job has ended.
		}
		lines = append(lines, l)
	})
	return lines, err
}

// ask reads one list over all namespaces, and asks the namespaces only when it differs from what they have said. The cluster goes on changing between two
// questions, and whatever does not fit because of that is asked for again a minute later.
func (a *asker) ask(ctx context.Context, s source) error {
	all, err := a.list(ctx, s, "")
	if err != nil {
		return err
	}
	places, asked := a.places[s.name], map[string]bool{}
	begins := places == nil
	if begins {
		places = map[string][]line{}
		a.places[s.name] = places
	}
	changed, _ := compare(places, all)
	if len(changed) == 0 && !begins { // At its beginning, the cluster can still know workloads that are gone by now.
		return nil
	}
	visit := func(namespace string) error {
		if asked[namespace] {
			return nil
		}
		lines, err := a.list(ctx, s, namespace)
		if err != nil {
			return err
		}
		asked[namespace], places[namespace] = true, lines
		return nil
	}

	// Mostly the rows that have changed stand where rows with these names stood before.
	for namespace, lines := range places {
		if slices.ContainsFunc(lines, func(l line) bool { return changed[l.name] }) {
			if err := visit(namespace); err != nil {
				return err
			}
		}
	}
	if changed, _ := compare(places, all); len(changed) > 0 {
		for _, namespace := range a.namespaces() {
			if err := visit(namespace); err != nil {
				return err
			}
		}
	}
	for {
		if _, missing := compare(places, all); !missing {
			break
		}
		namespace, err := a.stranger(ctx, s)
		if err != nil {
			return err
		}
		if namespace == "" {
			break // What is missing is gone by now.
		}
		a.found[namespace] = true
		if err := visit(namespace); err != nil {
			return err
		}
	}
	a.cluster.rows(s.name, places)
	return nil
}

func (a *asker) namespaces() []string {
	all := a.cluster.withReplicaSets()
	maps.Copy(all, a.found)
	return slices.Sorted(maps.Keys(all))
}

// stranger returns a namespace that has rows and that the program does not know, or nothing. This one row comes with its metadata, and only the namespace is
// taken from it.
func (a *asker) stranger(ctx context.Context, s source) (namespace string, err error) {
	query := url.Values{"limit": {"1"}}
	if all := a.namespaces(); len(all) > 0 {
		query.Set("fieldSelector", "metadata.namespace!="+strings.Join(all, ",metadata.namespace!="))
	}
	_, err = a.kubernetes.page(ctx, s.path(""), query, &table{}, func(r row) { namespace = r.Object.Metadata.Namespace })
	return namespace, err
}

// compare returns the names of the rows that stand only in the places or only in the whole list, and whether the places miss one.
func compare(places map[string][]line, all []line) (names map[string]bool, missing bool) {
	more := map[line]int{}
	for _, l := range all {
		more[l]++
	}
	for _, lines := range places {
		for _, l := range lines {
			more[l]--
		}
	}
	names = map[string]bool{}
	for l, n := range more {
		if n != 0 {
			names[l.name] = true
		}
		missing = missing || n > 0
	}
	return names, missing
}

// randomEnd is what Kubernetes puts behind a name when somebody lets it choose one.
var randomEnd = regexp.MustCompile(`-[bcdfghjklmnpqrstvwxz2456789]{5}$`)

// oneOff says whether a program has made up the end of a name: the minute of a run of a cron job, a long number or random letters. Such jobs come by the
// thousand, each with a name of its own, and the version of a run stands with its cron job.
func oneOff(name string) bool {
	i := strings.LastIndexByte(name, '-')
	if i < 0 {
		return false
	}
	end := name[i+1:]
	letters := strings.Trim(end, "0123456789") != ""
	digits := strings.ContainsAny(end, "0123456789")
	return digits && (letters && len(end) >= 5 || !letters && len(end) >= 3) || randomEnd.MatchString(name)
}
