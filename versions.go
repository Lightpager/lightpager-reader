package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lightpager/lightpager-reader/runs"
)

// replicaSet is one version of a deployment, or of a rollout of Argo.
type replicaSet struct {
	uid, name string
	owner     runs.Key
	revision  int
	created   time.Time
	// wanted is when somebody asked for the version. It is zero after a way back, because Kubernetes does not say when that was.
	wanted time.Time
	// copies is how many pods the whole deployment wants. Only the set with the highest revision has the present number.
	copies, ready int
	images        []runs.Image
	said          *runs.Said
	seen
}

// seen is what only somebody knows who has watched the version.
type seen struct {
	phase phase
	// since is when the version last began to run, and zero when the program did not see that.
	since time.Time
	// born says that the program has watched the version since it was made, and ran that it had a ready pod since the program knows it.
	born, ran bool
}

type phase int

const (
	// unsure is a version that is wanted and had no ready pod when the program began to watch. It can have run before.
	unsure phase = iota
	// idle is a version that has not run since it was last wanted. When it gets a ready pod, it begins to run.
	idle
	// live is a version that has run since it was last wanted. It stays live while none of its pods is ready for a while.
	live
)

// readReplicaSet reads a row, and answers false for a set that belongs to neither a deployment nor a rollout.
func readReplicaSet(r row, cluster string) (*replicaSet, bool) {
	m, a := r.Object.Metadata, r.Object.Metadata.Annotations
	kind, revision, revisions, copies := deployment, a.Revision, a.Revisions, a.Copies
	i := slices.IndexFunc(m.Owners, func(o owner) bool { return o.Controller })
	switch {
	case i < 0:
		return nil, false
	case m.Owners[i].Kind == "Rollout":
		kind, revision, revisions, copies = rollout, a.RolloutRevision, a.RolloutRevisions, a.RolloutCopies
	case m.Owners[i].Kind != "Deployment":
		return nil, false
	}
	s := &replicaSet{
		uid: m.UID, name: m.Name, owner: runs.Key{Kind: kind, Name: m.Owners[i].Name, Place: runs.Place{Cluster: cluster, Namespace: m.Namespace}},
		created: m.Created, wanted: m.Created, ready: r.number("Ready"),
		images: images(r.text("Containers"), r.text("Images")), said: said(a.Pipeline, m.Labels.Version, m.Labels.Datadog),
	}
	s.revision, _ = strconv.Atoi(revision)
	var err error
	if s.copies, err = strconv.Atoi(copies); err != nil {
		s.copies = r.number("Desired")
	}
	for number := range strings.SplitSeq(revisions, ",") {
		// Argo also notes the present number there.
		if n, err := strconv.Atoi(number); err == nil && n < s.revision {
			s.wanted = time.Time{}
		}
	}
	return s, true
}

// version says what the set does. wanted is true for the highest revision, and copies is how many pods the deployment wants.
func (s *replicaSet) version(wanted bool, copies int) runs.Version {
	v := runs.Version{ID: s.name, State: runs.Earlier, Wanted: s.wanted, Since: s.since, Ready: s.ready, Copies: copies, Images: s.images, Said: s.said}
	switch {
	case s.ready > 0:
		v.State = runs.Runs
	case wanted:
		v.State = runs.Starting
		if s.phase != live {
			v.Since = time.Time{} // Since belongs to the time before somebody went back to this version.
		}
	case s.born && !s.ran:
		v.State = runs.Failed
	}
	return v
}

// line is all that is read of a stateful set, a daemon set, a cron job or a job.
type line struct {
	name, containers, images string
	ready, copies, updated   int
	// word is whether a cron job is suspended, or the status of a job.
	word string
}

func readLine(kind string, r row) line {
	l := line{name: r.text("Name"), containers: r.text("Containers"), images: r.text("Images")}
	switch kind {
	case statefulSet:
		ready, copies, _ := strings.Cut(r.text("Ready"), "/")
		l.ready, _ = strconv.Atoi(ready)
		l.copies, _ = strconv.Atoi(copies)
	case daemonSet:
		l.ready, l.copies, l.updated = r.number("Ready"), r.number("Desired"), r.number("Up-to-date")
	case cronJob:
		l.word = r.text("Suspend")
	case job:
		l.word = r.text("Status")
	}
	return l
}

// mark names a version by its images, because Kubernetes gives it no name outside of a deployment. It stays the same after a restart of the program.
func (l line) mark() string {
	sum := sha256.Sum256([]byte(l.containers + "\n" + l.images))
	return hex.EncodeToString(sum[:6])
}

// unnamed is the id of a version whose pods run in the cluster and whose image no list names.
const unnamed = "unknown"

// part is a workload of one of the four other kinds. Its list shows the version that is wanted now and no older one.
type part struct {
	kind string
	line
	// old are the versions that were wanted before and whose pods can still be there, the newest first.
	old []runs.Version
	// turned says that the image is new since the last look.
	turned bool
	// alone is since when nothing speaks for the pods of the old versions any more.
	alone time.Time
	// fresh says that the program has seen the version come and has not seen it run yet, and since is when it then began to.
	fresh bool
	since time.Time
}

// newPart takes a workload that the program did not know. watched says that it did not exist a moment ago.
func newPart(kind string, l line, watched bool) *part {
	p := &part{kind: kind, line: l, fresh: watched}
	if kind == daemonSet && !watched && l.updated < l.copies {
		p.old = []runs.Version{{ID: unnamed}}
	}
	return p
}

// take takes the row as it is now. A stateful set and a daemon set change their pods one after the other.
func (p *part) take(l line) {
	before, began := p.line, p.since
	if p.line = l; l.mark() == before.mark() {
		return
	}
	p.fresh, p.since = true, time.Time{}
	if p.kind != statefulSet && p.kind != daemonSet {
		return
	}
	for i, old := range p.old {
		// Somebody can be going back to it, and then some of its pods may never have stopped.
		if old.ID == unnamed {
			p.fresh = false
		} else if old.ID == l.mark() {
			p.fresh, p.since = false, old.Since
			p.old = slices.Delete(p.old, i, i+1)
			break
		}
	}
	p.old = append([]runs.Version{{ID: before.mark(), Images: images(before.containers, before.images), Since: began}}, p.old...)
	p.turned, p.alone = true, time.Time{}
}

// versions returns the version that is wanted, and behind it those that may run beside it.
func (p *part) versions(at time.Time) []runs.Version {
	v := runs.Version{ID: p.mark(), State: runs.Starting, Ready: p.ready, Copies: p.copies, Images: images(p.containers, p.images)}
	mayBeOld := p.ready
	switch p.kind {
	case statefulSet:
		// The list does not say which pods are new. The controller stops a pod as soon as the one before is ready, so a set in which all pods are
		// ready for ten minutes has no old one left. One that is updated in parts looks the same, and there nobody can tell.
		p.leave(p.ready >= p.copies, 10*time.Minute, at)
		if len(p.old) > 0 && p.ready > 0 {
			v.State, v.Ready = runs.Runs, 0 // Nobody can say how many of the ready pods are new.
		}
	case daemonSet:
		updated := p.updated
		if p.turned {
			updated = 0 // The count can be a moment behind the new image, and then it is still that of the old one.
		}
		p.leave(updated >= p.copies, 0, at)
		if len(p.old) > 0 {
			v.Ready = max(0, p.ready-(p.copies-updated)) // Of the pods that are not ready, all count as new.
		}
		mayBeOld -= v.Ready
	case cronJob:
		if p.word != "True" {
			v.State = runs.Runs
		}
	case job:
		switch p.word {
		case "Suspended":
		case "Complete", "SuccessCriteriaMet":
			v.State = runs.Earlier
		case "Failed", "FailureTarget":
			v.State, v.Reason, v.Copies = runs.Failed, p.word, 1
		default:
			v.State, v.Ready, v.Copies = runs.Runs, 1, 1
		}
	}
	if v.Ready > 0 {
		v.State = runs.Runs
	}
	if v.State == runs.Runs && p.fresh {
		p.fresh, p.since = false, at
	}
	v.Since, p.turned = p.since, false
	all := []runs.Version{v}
	for _, old := range p.old {
		if old.State = runs.Earlier; mayBeOld > 0 {
			old.State = runs.Runs
		}
		all = append(all, old)
	}
	return all
}

// leave forgets the old versions once nothing has spoken for their pods for so long.
func (p *part) leave(alone bool, after time.Duration, at time.Time) {
	if !alone {
		p.alone = time.Time{}
		return
	}
	if p.alone.IsZero() {
		p.alone = at
	}
	if at.Sub(p.alone) >= after {
		p.old = nil
	}
}

// images splits the two cells in which a table joins the containers of a version with commas.
func images(containers, refs string) (all []runs.Image) {
	names, split := strings.Split(containers, ","), strings.Split(refs, ",")
	for i, ref := range split {
		if ref == "" || len(all) == runs.MaxImages {
			continue
		}
		image := runs.Image{Ref: ref}
		if len(names) == len(split) {
			image.Container = names[i]
		}
		_, image.Digest, _ = strings.Cut(ref, "@")
		all = append(all, image)
	}
	return all
}

var (
	commit     = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	repository = regexp.MustCompile(`^[\w.-]{1,100}/[\w.-]{1,100}$`)
)

// said returns the commit that stands beside a version. Of what the pipeline writes it takes the commit and the repository, and never the person. A label
// often holds the number of a release or a date, so it counts only when it looks like a commit.
func said(pipeline string, labels ...string) *runs.Said {
	var run struct {
		Commit     string `json:"commit"`
		Repository string `json:"repository"`
	}
	if json.Unmarshal([]byte(pipeline), &run) == nil && isCommit(run.Commit) {
		if !repository.MatchString(run.Repository) {
			run.Repository = ""
		}
		return &runs.Said{By: runs.Pipeline, Commit: run.Commit, Repository: run.Repository}
	}
	if i := slices.IndexFunc(labels, isCommit); i >= 0 {
		return &runs.Said{By: runs.Label, Commit: labels[i]}
	}
	return nil
}

func isCommit(s string) bool { return commit.MatchString(s) && strings.ContainsAny(s, "abcdef") }
