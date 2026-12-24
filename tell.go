package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/lightpager/lightpager-reader/runs"
)

const (
	wholeEvery = 30 * time.Minute
	// A change waits for this long, so that the changes of one deployment go out together.
	gatherTime = 3 * time.Second
	// Lightpager takes 30 messages a minute.
	between  = 2 * time.Second
	postTime = 30 * time.Second
	// patience is how long a list that cannot be read holds up what the others tell.
	patience = 5 * time.Minute
)

// tell sends a whole report at the start and every half an hour, and in between the services that change. What Lightpager does not take is not kept: the
// next whole report says it, as it is then. Only a report that Lightpager has put off in the middle goes on where it stopped, because a big one that begins
// anew each time would never come to its end.
func (p *program) tell(ctx context.Context) {
	id := ""
	for wait := time.Second; id == ""; wait = min(2*wait, time.Minute) {
		var err error
		if id, err = p.clusterID(ctx); err != nil && ctx.Err() == nil {
			p.log.WarnContext(ctx, "the id of the cluster cannot be read", slog.Any("error", err))
		}
		if id == "" && !sleep(ctx, wait) {
			return
		}
	}
	// Until Lightpager takes an empty message, it gets nothing else. Nobody may have pasted the line of this cluster there yet.
	open, whole, failures := false, time.Now(), 0
	var rest []runs.Report
	restIsWhole := false
	for ctx.Err() == nil {
		reports, isWhole := []runs.Report{{At: now()}}, false
		switch {
		case !open:
		case len(rest) > 0 && time.Since(rest[0].At) < wholeEvery:
			reports, isWhole = rest, restIsWhole
		default:
			if reports, isWhole = p.due(ctx, whole); len(reports) == 0 {
				continue
			}
		}
		left, status, err := p.send(ctx, id, reports)
		rest = nil
		if status == http.StatusOK {
			failures = 0
			switch {
			case !open:
				open, whole = true, time.Now()
			case isWhole:
				whole = time.Now().Add(wholeEvery)
			}
			continue
		}
		if ctx.Err() != nil {
			return
		}
		p.log.WarnContext(ctx, advice(status, id), slog.Int("answer", status), slog.Any("error", err))
		open = open && status != http.StatusUnauthorized && status != http.StatusConflict
		whole = time.Now()
		if status == http.StatusTooManyRequests {
			if rest, restIsWhole = left, isWhole; len(left) < len(reports) {
				failures = 0
			}
		}
		sleep(ctx, pause(status, failures))
		failures++
	}
}

// due waits until there is something to tell and returns it: everything when a whole report is due, and else what has changed. It returns nothing when it
// is worth asking again.
func (p *program) due(ctx context.Context, whole time.Time) (reports []runs.Report, isWhole bool) {
	if time.Now().Before(whole) {
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After(time.Until(whole)):
		case <-p.cluster.news:
			sleep(ctx, gatherTime)
			return p.changes(), false
		}
	}
	if report, ok := p.cluster.whole(); ok {
		return runs.Split(report), true
	}
	select { // A list was not read yet, or Kubernetes does not answer.
	case <-ctx.Done():
	case <-p.cluster.news:
	case <-time.After(gatherTime):
	}
	if time.Since(whole) > patience {
		return p.changes(), false
	}
	return nil, false
}

func (p *program) changes() []runs.Report {
	services := p.cluster.changes()
	if len(services) == 0 {
		return nil
	}
	return runs.Split(runs.Report{At: now(), Services: services})
}

// send sends the reports one after the other until Lightpager does not take one. It returns those that are left, and the number of the last answer, which is
// zero without an answer.
func (p *program) send(ctx context.Context, id string, reports []runs.Report) (left []runs.Report, status int, err error) {
	for n, report := range reports {
		sleep(ctx, time.Until(p.sent.Add(between)))
		status, err = p.post(ctx, id, report)
		p.sent = time.Now()
		if status != http.StatusOK {
			return reports[n:], status, err
		}
	}
	return nil, status, err
}

func (p *program) post(ctx context.Context, id string, report runs.Report) (status int, err error) {
	body, err := json.Marshal(report)
	if err != nil {
		return 0, err
	}
	token, err := os.ReadFile(p.tokenFile) //nolint:gosec // The settings name the file. A new token counts from the next message on.
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, postTime)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.address, bytes.NewReader(body))
	if err != nil {
		return 0, bare(err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Lightpager-Cluster", id)
	req.Header.Set("X-Lightpager-Program", version)
	p.log.InfoContext(ctx, "this goes to Lightpager, with the token of the connection", slog.String("cluster_id", id), slog.String("program", version),
		slog.Any("message", json.RawMessage(body)))
	res, err := p.lightpager.Do(req) //nolint:gosec // The customer's settings name the address.
	if err != nil {
		return 0, bare(err)
	}
	_ = res.Body.Close()
	return res.StatusCode, nil
}

// advice says in plain words what a person can do about an answer.
func advice(status int, id string) string {
	switch status {
	case 0:
		return "Lightpager cannot be reached. The program needs a way out on port 443, or the address of your proxy in the value proxy of the chart"
	case http.StatusUnauthorized:
		return "Lightpager does not take the token. The cluster was disconnected, nobody pasted its line within a day, or the token belongs to another cluster. " +
			"Take the program away, and install it again with a new command from Integrations, Kubernetes"
	case http.StatusConflict:
		return "Lightpager waits for the line of this cluster. Paste it under Integrations, Kubernetes: lightpager:kubernetes:" + id
	case http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity, http.StatusNotFound:
		return "Lightpager does not understand this version of the program, so install the newest one"
	case http.StatusTooManyRequests:
		return "Lightpager takes no more messages for a moment"
	}
	return "Lightpager or a proxy on the way to it has a fault, and the program tries again"
}

// pause is how long the program waits after a failure. It grows, except while somebody is about to paste the line.
func pause(status, failures int) time.Duration {
	first, most := 5*time.Second, 5*time.Minute
	switch status {
	case http.StatusConflict:
		first, most = 15*time.Second, 15*time.Second
	case http.StatusUnauthorized:
		first, most = time.Minute, 10*time.Minute
	}
	wait := min(first<<min(failures, 10), most)
	return wait/2 + rand.N(wait/2) //nolint:gosec // The jitter of a pause is no secret.
}
