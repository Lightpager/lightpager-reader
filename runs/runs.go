// Package runs says which versions of a customer's services there are, which of them run, and since when. Every cloud delivers the same Report,
// whether our reader asks the cloud or the customer's own side tells us. It holds names, images, counts and times. No field takes an environment
// value, a command, a log line or a person, and Decode refuses a message with a field that is not here.
//
// The program in a customer's cluster of Kubernetes fills only a part of it. Of a Report: At, Services, WholeSince, Named and Trouble. Of a Place: Cluster
// and Namespace. Of a Service: its Key and its Versions. Of a Version: ID, State, Wanted, Since, Ready, Copies, Reason, Images and Said. Of an Image:
// Container, Ref and Digest. Of a Trouble: Place, Kind and Why. Connection is what Lightpager fills in, and the
// other fields hold what AWS, Google Cloud and Azure say when Lightpager asks them.
package runs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Place is where a service runs, in the words of its cloud. An empty field means that the cloud has no such thing.
type Place struct {
	// Account is the AWS account, the Google project or the Azure subscription.
	Account string `json:"account,omitempty"`
	Region  string `json:"region,omitempty"`
	Cluster string `json:"cluster,omitempty"`
	// Namespace is that of Kubernetes, or the resource group of Azure.
	Namespace string `json:"namespace,omitempty"`
}

// Key tells a service from every other one of its connection.
type Key struct {
	// Kind is what the cloud calls it, in one word: ecs_service, deployment, stateful_set, daemon_set, cron_job, job, rollout, cloud_run_service,
	// web_app or function_app.
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Place Place  `json:"place"`
}

// Service is one service with the versions of it that its cloud still knows, the newest first.
type Service struct {
	Key
	Versions []Version `json:"versions,omitempty"`
	// Complete says that there was no version before the last one of the list. Without it the list is only as long as the cloud's memory.
	Complete bool `json:"complete,omitempty"`
}

// State is what a version does.
type State string

const (
	// Runs is a version of which at least one copy answers. Two versions can run at once.
	Runs State = "runs"
	// Starting is the version that is wanted while nothing of it is ready yet. Of one at Google it says that nobody knows yet whether it gets any traffic.
	Starting State = "starting"
	// Failed is a version that did not come up or was taken back.
	Failed State = "failed"
	// Earlier is a version that was wanted before. Whether it ever ran is only known when it has a Since.
	Earlier State = "earlier"
)

// Version is one version of a service as its cloud counts them. Two versions can run the same code with another setting.
type Version struct {
	ID    string `json:"id"`
	State State  `json:"state"`
	// Wanted is when somebody asked for the version, and Since when it began to run. A zero Since means that nobody knows.
	Wanted time.Time `json:"wanted,omitzero"`
	Since  time.Time `json:"since,omitzero"`
	// Ended is when a cloud had taken a failed version back by itself. It is zero when nobody knows that, and AWS alone says it.
	Ended time.Time `json:"ended,omitzero"`
	// AtLeast says that the version ran before Since already.
	AtLeast bool `json:"at_least,omitempty"`
	// Ready and Copies are the copies that answer and that the whole service wants, and Percent the share of the traffic. A cloud has one of the two.
	Ready   int `json:"ready,omitempty"`
	Copies  int `json:"copies,omitempty"`
	Percent int `json:"percent,omitempty"`
	// Setting names what makes a version besides its images, such as the task definition of ECS.
	Setting string `json:"setting,omitempty"`
	// Reason is the cloud's own word for a failure, such as ROLLBACK_SUCCESSFUL.
	Reason string  `json:"reason,omitempty"`
	Images []Image `json:"images,omitempty"`
	// Said is the commit that the place itself names. It is only as good as whoever wrote it there.
	Said *Said `json:"said,omitempty"`
	// Log is what has to be remembered of Google's log, because its lines come in any order: what runs, and since when, follows from all of them.
	Log Log `json:"log,omitzero"`
}

// Log is what the lines of a log have said of a version.
type Log struct {
	// Heard are the newest times at which a line gave the version traffic, the oldest first.
	Heard []time.Time `json:"heard,omitempty"`
	// Up says that the version was ready once. After that it has not failed, whatever comes.
	Up bool `json:"up,omitempty"`
	// Made is when the service itself was made, and stands on its newest version. What had traffic before that belongs to a service of the same name that
	// somebody has deleted, so it does not run.
	Made time.Time `json:"made,omitzero"`
	// Ended is the last end of a service of this name, and stands there too while no line speaks against it. It can be the end of the service before this
	// one, or one that somebody only asked for to check it. So it never says to which service a line belongs.
	Ended time.Time `json:"ended,omitzero"`
}

// Image is what one container of a version runs.
type Image struct {
	Container string `json:"container,omitempty"`
	// Ref is the image as the version names it, with its tag.
	Ref    string `json:"ref"`
	Digest string `json:"digest,omitempty"`
	// Tags are all tags that the registry knows for this digest, and NoTags says why nobody could read them.
	Tags   []string `json:"tags,omitempty"`
	NoTags NoTags   `json:"no_tags,omitempty"`
	// Pushed is when the registry got the image. The commit that was building then is probably the one inside.
	Pushed time.Time `json:"pushed,omitzero"`
}

// NoTags is why the tags of an image are not known.
type NoTags string

const (
	// NotConnected is an image in an account that nobody has connected.
	NotConnected NoTags = "not_connected"
	// NotOpened is a registry that refuses us.
	NotOpened NoTags = "not_opened"
	// Gone is an image that the registry no longer has.
	Gone NoTags = "gone"
	// NoAnswer is a registry that did not answer. It is worth asking again.
	NoAnswer NoTags = "no_answer"
	// NotAsked is an image of an earlier version whose tags nobody has asked for. It says nothing about the image.
	NotAsked NoTags = "not_asked"
)

// Said is a commit that a deploy tool wrote beside the version.
type Said struct {
	By     By     `json:"by"`
	Commit string `json:"commit"`
	// Repository is owner/name, when the tool wrote it.
	Repository string `json:"repository,omitempty"`
}

// By is who named the commit.
type By string

const (
	// Pipeline is the pipeline that deployed. It names the commit that started the run, which is not always the one that was built.
	Pipeline By = "pipeline"
	// Label is a label that stays on the service when somebody deploys by hand later.
	Label By = "label"
	// Push is a deployment that Git itself made from this commit.
	Push By = "push"
	// Record is a note about the last deployment of an app that runs an image. It stays when somebody changes the image by hand or with Terraform.
	Record By = "record"
)

// Why is what keeps us from seeing a place.
type Why string

const (
	// Closed is a place that refuses us.
	Closed Why = "closed"
	// Silent is a place that did not answer this time.
	Silent Why = "silent"
	// NoRight is a role that lacks a right which we need everywhere.
	NoRight Why = "no_right"
)

// Trouble is a place of the connection that we could not read. A place with nothing but its account is the whole connection.
type Trouble struct {
	Place Place `json:"place"`
	// Kind is the only kind of service there that we could not read. Without one it is every kind.
	Kind string `json:"kind,omitempty"`
	// Service is the name of the only service there that we could not read. The others were read.
	Service string `json:"service,omitempty"`
	// At is when a log said something about this one service that we cannot read. It ends with the next line that we can read. Any other trouble has none,
	// because it ends with the next look.
	At time.Time `json:"at,omitzero"`
	// Images is an image repository whose tags we could not read. The services of the place were read all the same.
	Images string `json:"images,omitempty"`
	Why    Why    `json:"why"`
}

// Report is what one look at a connection found. A big connection comes in several reports, one after the other.
type Report struct {
	// Connection is the id of the cloud connection. Lightpager fills it in for a message that comes from a cluster.
	Connection string `json:"connection,omitempty"`
	// At is when the cloud answered.
	At       time.Time `json:"at"`
	Services []Service `json:"services,omitempty"`
	// WholeSince is set on the last report of a whole look. A service of the connection that no report has named since then is gone, unless a
	// Trouble covers its place and its kind.
	WholeSince time.Time `json:"whole_since,omitzero"`
	// Named is how many services all reports of the whole look have named, on the last one. When fewer have arrived, a part was lost, and nothing
	// that is missing is gone.
	Named   int       `json:"named,omitempty"`
	Trouble []Trouble `json:"trouble,omitempty"`
	// Regions are those in which a look through all regions has found a cluster, on its last report.
	Regions []string `json:"regions,omitempty"`
	// Tried is the answer to a look with Try.
	Tried *Tried `json:"tried,omitempty"`
}

// Tried says whether the connection works and only for us.
type Tried struct {
	OK bool `json:"ok"`
	// Account is what the cloud says that it is, so that the page can name it.
	Account string  `json:"account,omitempty"`
	Why     Refusal `json:"why,omitempty"`
}

// Refusal is why a connection was not made.
type Refusal string

const (
	// CannotOpen is a role or an identity that does not open for us.
	CannotOpen Refusal = "cannot_open"
	// OpensForOthers is a role that opens without the id of this connection, so that others could use it through us.
	OpensForOthers Refusal = "opens_for_others"
	// NothingAllowed is a role that opens and allows none of the calls.
	NothingAllowed Refusal = "nothing_allowed"
)

// The most that a report holds.
const (
	MaxBytes    = 200 << 10
	MaxServices = 500
	MaxVersions = 25
	MaxImages   = 20
	MaxHeard    = 10
	maxTags     = 50
	maxText     = 1024
)

// ErrTooBig is a message over MaxBytes.
var ErrTooBig = errors.New("runs: the message is too big")

// Decode reads a report that somebody outside has sent. An error never holds a part of the message, because it can hold anything.
func Decode(from io.Reader) (r Report, err error) {
	raw, err := io.ReadAll(io.LimitReader(from, MaxBytes+1))
	if err != nil {
		return Report{}, errors.New("runs: the message could not be read")
	}
	if len(raw) > MaxBytes {
		return Report{}, ErrTooBig
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&r) != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		return Report{}, errors.New("runs: the message is no report")
	}
	return r, r.Validate()
}

// Validate reports a report that no reader of ours makes. The error names the field and never its value.
func (r Report) Validate() error {
	if r.At.IsZero() {
		return errors.New("runs: the report has no time")
	}
	if r.Named < 0 {
		return errors.New("runs: the report has a count that cannot be")
	}
	if len(r.Services) > MaxServices {
		return fmt.Errorf("runs: the report has more than %d services", MaxServices)
	}
	for _, s := range r.Services {
		if err := s.validate(); err != nil {
			return err
		}
	}
	for _, t := range r.Trouble {
		if !t.Place.valid() || !text(t.Kind) || !text(t.Service) || !text(t.Images) || !slices.Contains([]Why{Closed, Silent, NoRight}, t.Why) {
			return errors.New("runs: a trouble has no such place, kind, service or reason")
		}
	}
	if slices.ContainsFunc(r.Regions, func(region string) bool { return !word(region) }) {
		return errors.New("runs: a region has no such name")
	}
	return nil
}

func (s Service) validate() error {
	if !word(s.Kind) || !word(s.Name) || !s.Place.valid() {
		return errors.New("runs: a service has no kind, no name or no such place")
	}
	if len(s.Versions) > MaxVersions {
		return fmt.Errorf("runs: a service has more than %d versions", MaxVersions)
	}
	for _, v := range s.Versions {
		if !word(v.ID) || !slices.Contains([]State{Runs, Starting, Failed, Earlier}, v.State) || !text(v.Setting) || !text(v.Reason) {
			return errors.New("runs: a version has no id, no such state, or no such setting or reason")
		}
		if v.Ready < 0 || v.Copies < 0 || v.Percent < 0 || v.Percent > 100 || len(v.Images) > MaxImages || len(v.Log.Heard) > MaxHeard {
			return errors.New("runs: a version has a count that cannot be")
		}
		if v.Said != nil && (!word(v.Said.Commit) || !text(v.Said.Repository) || !slices.Contains([]By{Pipeline, Label, Push, Record}, v.Said.By)) {
			return errors.New("runs: a version says no such commit")
		}
		for _, i := range v.Images {
			if !word(i.Ref) || !text(i.Container) || !text(i.Digest) || len(i.Tags) > maxTags || slices.ContainsFunc(i.Tags, func(t string) bool { return !word(t) }) ||
				!slices.Contains([]NoTags{"", NotConnected, NotOpened, Gone, NoAnswer, NotAsked}, i.NoTags) {
				return errors.New("runs: an image has no such name, digest or tag")
			}
		}
	}
	return nil
}

func (p Place) valid() bool {
	return text(p.Account) && text(p.Region) && text(p.Cluster) && text(p.Namespace)
}

// text is a short text without control characters, because a database takes no NUL and a log line no line break.
func text(s string) bool {
	return len(s) <= maxText && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func word(s string) bool { return s != "" && text(s) }

// Split cuts what a look has found into reports that each fit into one message. Only the last one carries the end of the look and its troubles. A
// service that is too big for one message loses its oldest versions.
func Split(whole Report) []Report {
	room := MaxBytes - 8<<10
	head := Report{Connection: whole.Connection, At: whole.At}
	out, now, size := []Report{}, head, 0
	for _, s := range whole.Services {
		raw, _ := json.Marshal(s) // It holds only texts, numbers and times.
		for len(raw) > room && len(s.Versions) > 1 {
			s.Versions, s.Complete = s.Versions[:len(s.Versions)-1], false
			raw, _ = json.Marshal(s)
		}
		if len(now.Services) > 0 && (size+len(raw) > room || len(now.Services) == MaxServices) {
			out, now, size = append(out, now), head, 0
		}
		now.Services, size = append(now.Services, s), size+len(raw)
	}
	now.WholeSince, now.Trouble, now.Regions, now.Tried = whole.WholeSince, whole.Trouble, whole.Regions, whole.Tried
	if !whole.WholeSince.IsZero() {
		now.Named = len(whole.Services)
	}
	return append(out, now)
}
