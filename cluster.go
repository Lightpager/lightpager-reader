package main

import (
	"cmp"
	"context"
	"iter"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/lightpager/lightpager-reader/runs"
)

// The kinds of a report. Deployments and rollouts come from their replica sets, and the four others from lists of their own.
const (
	deployment  = "deployment"
	rollout     = "rollout"
	statefulSet = "stateful_set"
	daemonSet   = "daemon_set"
	cronJob     = "cron_job"
	job         = "job"
)

// kindsOf returns the kinds of a report that come from a list.
func kindsOf(list string) []string {
	if list == replicaSets {
		return []string{deployment, rollout}
	}
	return []string{list}
}

// unwatched is how long after the last look at a list nobody can say any more when something there began.
const unwatched = 3 * time.Minute

// reading says how well the program knows the workloads that come from one list.
type reading int

const (
	// unread is a list that nobody has read yet, or not since Kubernetes stopped answering.
	unread reading = iota
	known
	// denied is a list for which the role of the program lacks the right.
	denied
)

// cluster is what the program knows of the cluster. One loop writes the replica sets into it and another one the four other kinds, and a third one tells
// Lightpager about both.
type cluster struct {
	// name is the one that the alerts use for the cluster.
	name string
	log  *slog.Logger
	// news holds a word when there may be something to tell.
	news chan struct{}
	// begun is closed when the replica sets were read for the first time, because the namespaces are known from then on.
	begun chan struct{}
	begin sync.Once

	mu sync.Mutex
	// sets are the versions of each deployment and rollout, the newest first.
	sets  map[runs.Key][]*replicaSet
	parts map[runs.Key]*part
	// namespaces are those that hold a replica set.
	namespaces map[string]bool
	readings   map[string]reading
	// looked is when each list of the four other kinds was last read.
	looked   map[string]time.Time
	services map[runs.Key]runs.Service
	changed  map[runs.Key]bool
	unfit    map[runs.Key]bool
}

func newCluster(name string, log *slog.Logger) *cluster {
	return &cluster{
		name: name, log: log, news: make(chan struct{}, 1), begun: make(chan struct{}),
		sets: map[runs.Key][]*replicaSet{}, parts: map[runs.Key]*part{}, namespaces: map[string]bool{}, readings: map[string]reading{},
		looked: map[string]time.Time{}, services: map[runs.Key]runs.Service{}, changed: map[runs.Key]bool{}, unfit: map[runs.Key]bool{},
	}
}

func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

// read notes how the last question for a list ended, and answers whether that is new. What a list has told before does not count any more once the role
// has lost the right to it.
func (c *cluster) read(list string, how reading) (isNew bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if before, asked := c.readings[list]; asked && before == how {
		return false
	}
	c.readings[list] = how
	if list == replicaSets && how != unread {
		c.begin.Do(func() { close(c.begun) })
	}
	if how == denied {
		delete(c.looked, list)
		for key := range c.services {
			if slices.Contains(kindsOf(list), key.Kind) {
				delete(c.sets, key)
				delete(c.parts, key)
				c.drop(key)
			}
		}
	}
	c.tell()
	return true
}

func (c *cluster) tell() {
	select {
	case c.news <- struct{}{}:
	default:
	}
}

// listed takes a whole list of replica sets. unbroken says that the stream of changes went on until just before it. Else nobody has seen what a version
// did in the meantime, so the program no longer says of it that it never ran, or when it begins to.
func (c *cluster) listed(sets []*replicaSet, namespaces map[string]bool, unbroken bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	before, old := map[string]seen{}, c.sets
	for _, versions := range old {
		for _, s := range versions {
			before[s.uid] = s.seen
		}
	}
	c.sets, c.namespaces = map[runs.Key][]*replicaSet{}, namespaces
	for _, s := range sets {
		if s.seen = before[s.uid]; !unbroken {
			if s.born = false; s.phase == idle {
				s.phase = unsure
			}
		}
		c.sets[s.owner] = append(c.sets[s.owner], s)
	}
	for key := range old {
		if c.sets[key] == nil {
			c.gone(key)
		}
	}
	for key := range c.sets {
		c.settle(key, time.Time{})
	}
}

// change takes one change that the stream of replica sets has brought.
func (c *cluster) change(what string, s *replicaSet) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.namespaces[s.owner.Place.Namespace] = true
	s.born = what == "ADDED"
	if s.born {
		s.phase = idle
	}
	var sets []*replicaSet
	for _, other := range c.sets[s.owner] {
		if other.uid == s.uid {
			s.seen = other.seen
		} else if other.name != s.name {
			sets = append(sets, other)
		}
	}
	if what != "DELETED" {
		sets = append(sets, s)
	}
	if len(sets) == 0 {
		delete(c.sets, s.owner)
		c.gone(s.owner)
		return
	}
	c.sets[s.owner] = sets
	c.settle(s.owner, now())
}

// settle works out what each version of a deployment does. at is the time of the change that the program has just seen, and zero for a list.
func (c *cluster) settle(key runs.Key, at time.Time) {
	sets := c.sets[key]
	slices.SortFunc(sets, func(a, b *replicaSet) int {
		return cmp.Or(cmp.Compare(b.revision, a.revision), b.created.Compare(a.created), cmp.Compare(a.name, b.name))
	})
	var versions []runs.Version
	for i, s := range sets {
		wanted := i == 0
		switch {
		case s.ready > 0 && s.phase != live:
			s.since = time.Time{}
			if s.phase == idle {
				s.since = at
			}
			s.phase, s.ran = live, true
		case s.ready == 0 && !wanted:
			s.phase = idle
		}
		versions = append(versions, s.version(wanted, sets[0].copies))
	}
	c.put(runs.Service{Key: key, Versions: versions})
}

// rows takes all rows of one of the four other kinds, by namespace.
func (c *cluster) rows(kind string, places map[string][]line) {
	c.mu.Lock()
	defer c.mu.Unlock()
	present := map[runs.Key]bool{}
	for namespace, lines := range places {
		for _, l := range lines {
			key := runs.Key{Kind: kind, Name: l.name, Place: runs.Place{Cluster: c.name, Namespace: namespace}}
			present[key] = true
			if c.parts[key] == nil {
				c.parts[key] = newPart(kind, l, c.watched(kind))
			} else {
				c.parts[key].take(l)
			}
		}
	}
	for key := range c.parts {
		if key.Kind == kind && !present[key] {
			delete(c.parts, key)
			c.gone(key)
		}
	}
}

// watched says whether the program has read a list a moment ago, so that it has seen whatever began there since.
func (c *cluster) watched(kind string) bool { return now().Sub(c.looked[kind]) < unwatched }

// settleParts works out what the workloads of one of the four other kinds do. It runs every minute, because only time shows that an old version is gone.
func (c *cluster) settleParts(kind string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, p := range c.parts {
		if key.Kind == kind {
			p.fresh = p.fresh && c.watched(kind)
			c.put(runs.Service{Key: key, Versions: p.versions(now())})
		}
	}
	c.looked[kind] = now()
}

// put keeps a service as it is now, and remembers it for the next report when something in it has changed.
func (c *cluster) put(s runs.Service) {
	s.Versions = fit(s.Versions)
	if err := (runs.Report{At: now(), Services: []runs.Service{s}}).Validate(); err != nil {
		// Lightpager would refuse the whole message because of this one service.
		if !c.unfit[s.Key] {
			c.log.WarnContext(context.Background(), "a workload cannot be told", slog.String("kind", s.Kind), slog.String("namespace", s.Place.Namespace),
				slog.String("name", s.Name), slog.Any("error", err))
		}
		c.unfit[s.Key] = true
		c.drop(s.Key)
		return
	}
	if before, ok := c.services[s.Key]; ok && reflect.DeepEqual(before, s) {
		return
	}
	c.services[s.Key], c.changed[s.Key] = s, true
	c.tell()
}

// gone forgets a service that Kubernetes no longer has, and tells that at once: one without a version runs nowhere.
func (c *cluster) gone(key runs.Key) {
	if _, known := c.services[key]; known {
		delete(c.services, key)
		c.changed[key] = true
		c.tell()
	}
}

// drop forgets a service of which the program can say nothing any more.
func (c *cluster) drop(key runs.Key) {
	delete(c.services, key)
	delete(c.changed, key)
}

// fit leaves out the oldest versions that do not run when there are more than a report may hold.
func fit(versions []runs.Version) []runs.Version {
	for i := len(versions) - 1; i >= 0 && len(versions) > runs.MaxVersions; i-- {
		if versions[i].State != runs.Runs {
			versions = slices.Delete(versions, i, i+1)
		}
	}
	return versions[:min(len(versions), runs.MaxVersions)]
}

// withReplicaSets returns the namespaces that hold a replica set.
func (c *cluster) withReplicaSets() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.namespaces)
}

// changes returns the services that have changed since the last report.
func (c *cluster) changes() []runs.Service {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.report(maps.Keys(c.changed))
}

// whole returns everything that runs in the cluster. It answers false while a list is not read, because Lightpager takes for gone what a whole report does
// not name.
func (c *cluster) whole() (runs.Report, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := now()
	whole := runs.Report{At: at, WholeSince: at}
	for _, s := range sources {
		switch c.readings[s.name] {
		case unread:
			return runs.Report{}, false
		case denied:
			for _, kind := range kindsOf(s.name) {
				whole.Trouble = append(whole.Trouble, runs.Trouble{Place: runs.Place{Cluster: c.name}, Kind: kind, Why: runs.NoRight})
			}
		}
	}
	whole.Services = c.report(maps.Keys(c.services))
	return whole, true
}

func (c *cluster) report(keys iter.Seq[runs.Key]) []runs.Service {
	var services []runs.Service
	for _, key := range slices.SortedFunc(keys, func(a, b runs.Key) int {
		return cmp.Or(cmp.Compare(a.Place.Namespace, b.Place.Namespace), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind))
	}) {
		s := c.services[key]
		s.Key = key // One that is gone has nothing but its name.
		services = append(services, s)
	}
	c.changed = map[runs.Key]bool{}
	return services
}
