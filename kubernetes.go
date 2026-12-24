package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// asTable names no second choice. With one, a server that knows no tables would send whole objects instead of refusing.
	asTable  = "application/json;as=Table;g=meta.k8s.io;v=v1"
	pageSize = "500"
	pageTime = time.Minute
	// A stream of changes ends after half an hour, and the list after it finds whatever the stream has missed.
	streamTime = 30 * time.Minute
)

// No error holds a part of an answer, because an answer can hold anything.
var (
	errNoTable    = errors.New("the answer of Kubernetes is no table, so the rest of it was not read")
	errCutOff     = errors.New("the answer of Kubernetes ended too early or cannot be read")
	errNewColumns = errors.New("the tables of this Kubernetes have other columns than the program knows, so it needs a newer version")
)

// refusal is the number with which Kubernetes refuses an answer. Nobody reads the text beside it.
type refusal int

func (r refusal) Error() string {
	text := "Kubernetes answers " + strconv.Itoa(int(r))
	switch r {
	case http.StatusUnauthorized:
		text += ", because it does not know the token of the program"
	case http.StatusForbidden:
		text += ", because the role of the program lacks the right"
	}
	return text
}

// kubernetes asks the API server of the cluster for tables. A table has a column for images and none for environment values.
type kubernetes struct {
	address   string
	tokenFile string
	client    *http.Client
}

// clusterClient trusts the certificate of this one cluster. It takes no proxy, because the API server stands in the cluster.
func clusterClient(caFile string) (*http.Client, error) {
	pem, err := os.ReadFile(caFile) //nolint:gosec // The settings of the program name the file.
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("the file with the certificate of the cluster holds none")
	}
	return &http.Client{CheckRedirect: noRedirect, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: pageTime, IdleConnTimeout: 90 * time.Second,
		// A quiet stream looks like a connection that somebody on the way has dropped, so a ping tells them apart.
		HTTP2: &http.HTTP2Config{SendPingTimeout: 30 * time.Second},
	}}, nil
}

// noRedirect keeps a token and a message from going anywhere but to the address in the settings.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (k *kubernetes) get(ctx context.Context, path string, query url.Values) (io.ReadCloser, error) {
	token, err := os.ReadFile(k.tokenFile) //nolint:gosec // The settings name the file, and Kubernetes puts a new token there every hour.
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.address+path+"?"+query.Encode(), http.NoBody)
	if err != nil {
		return nil, errors.New("the address of Kubernetes is no address")
	}
	req.Header.Set("Accept", asTable)
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("User-Agent", "lightpager-reader/"+version)
	res, err := k.client.Do(req) //nolint:gosec // Kubernetes or the settings name the address.
	if err != nil {
		return nil, bare(err)
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, refusal(res.StatusCode)
	}
	return res.Body, nil
}

// bare takes the address out of an error, because ours holds the id of the connection.
func bare(err error) error {
	var at *url.Error
	if errors.As(err, &at) {
		return at.Err
	}
	return err
}

// list reads a whole list page by page. It returns the moment of the list, from which a stream of changes goes on.
func (k *kubernetes) list(ctx context.Context, path string, query url.Values, t *table, each func(row)) (moment string, err error) {
	asked := url.Values{"limit": {pageSize}}
	maps.Copy(asked, query)
	for {
		h, err := k.page(ctx, path, asked, t, each)
		if err != nil {
			return "", err
		}
		if h.Continue == "" {
			return h.ResourceVersion, nil
		}
		asked.Set("continue", h.Continue)
	}
}

func (k *kubernetes) page(ctx context.Context, path string, query url.Values, t *table, each func(row)) (head, error) {
	ctx, cancel := context.WithTimeout(ctx, pageTime)
	defer cancel()
	body, err := k.get(ctx, path, query)
	if err != nil {
		return head{}, err
	}
	defer func() { _ = body.Close() }()
	return t.read(json.NewDecoder(body), each)
}

// follow reads the changes after a moment until the stream ends. A change that comes as a whole object ends it too, which happens when the server
// fails to make a table of it. The next list then has the row, or an error.
func (k *kubernetes) follow(ctx context.Context, path, moment string, t *table, each func(change string, r row)) error {
	ctx, cancel := context.WithTimeout(ctx, streamTime+pageTime)
	defer cancel()
	body, err := k.get(ctx, path, url.Values{
		"watch": {"1"}, "resourceVersion": {moment}, "timeoutSeconds": {strconv.Itoa(int(streamTime / time.Second))},
	})
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	d := json.NewDecoder(body)
	for d.More() { // {"type":"MODIFIED","object":<a table with one row>}
		var words [4]json.Token
		for i := range words {
			if words[i], err = d.Token(); err != nil {
				return errCutOff
			}
		}
		if words[0] != json.Delim('{') || words[1] != "type" || words[3] != "object" {
			return errNoTable
		}
		change, _ := words[2].(string)
		if _, err := t.read(d, func(r row) { each(change, r) }); err != nil {
			return err
		}
		if _, err := d.Token(); err != nil {
			return errCutOff
		}
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errCutOff
	}
	return nil
}

// clusterID returns the id of the namespace kube-system. Kubernetes has made it at random, so it tells this cluster from every other one.
func (k *kubernetes) clusterID(ctx context.Context) (id string, err error) {
	_, err = k.page(ctx, "/api/v1/namespaces/kube-system", nil, &table{}, func(r row) { id = r.Object.Metadata.UID })
	if err == nil && id == "" {
		err = errCutOff
	}
	return id, err
}

// table reads tables of one kind. In a stream of changes only the first table names the columns, so they are kept.
type table struct {
	needs   []string
	columns []string
}

// head is what stands before the rows of a list.
type head struct {
	ResourceVersion string `json:"resourceVersion"`
	Continue        string `json:"continue"`
}

// row is all that is kept of a row. Its metadata comes only with the replica sets.
type row struct {
	Cells  []any `json:"cells"`
	Object struct {
		Metadata metadata `json:"metadata"`
	} `json:"object"`
	table *table
}

// metadata names every field that is read. No other annotation or label is kept, because it can hold the applied file with environment values.
type metadata struct {
	Name        string      `json:"name"`
	Namespace   string      `json:"namespace"`
	UID         string      `json:"uid"`
	Created     time.Time   `json:"creationTimestamp"`
	Owners      []owner     `json:"ownerReferences"`
	Annotations annotations `json:"annotations"`
	Labels      struct {
		Version string `json:"app.kubernetes.io/version"`
		Datadog string `json:"tags.datadoghq.com/version"`
	} `json:"labels"`
}

type owner struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Controller bool   `json:"controller"`
}

type annotations struct {
	Revision string `json:"deployment.kubernetes.io/revision"`
	// Revisions are the earlier numbers of a version that somebody went back to.
	Revisions string `json:"deployment.kubernetes.io/revision-history"`
	// Copies is how many pods the whole deployment wants.
	Copies string `json:"deployment.kubernetes.io/desired-replicas"`

	RolloutRevision  string `json:"rollout.argoproj.io/revision"`
	RolloutRevisions string `json:"rollout.argoproj.io/revision-history"`
	RolloutCopies    string `json:"rollout.argoproj.io/desired-replicas"`

	// Pipeline is what the GitHub action azure/k8s-deploy writes about its run.
	Pipeline string `json:"actions.github.com/k8s-deploy"`
}

func (r row) cell(column string) any {
	if i := slices.Index(r.table.columns, column); i >= 0 && i < len(r.Cells) {
		return r.Cells[i]
	}
	return nil
}

func (r row) text(column string) string {
	s, _ := r.cell(column).(string)
	return s
}

func (r row) number(column string) int {
	n, _ := r.cell(column).(float64)
	return int(n)
}

// read reads one table and hands on each row. The first word of every answer of Kubernetes is its kind, so of a whole object, which holds environment
// values, nothing is read but that word.
func (t *table) read(d *json.Decoder, each func(row)) (h head, err error) {
	for _, want := range []json.Token{json.Delim('{'), "kind", "Table"} {
		switch word, err := d.Token(); {
		case err != nil:
			return h, errCutOff
		case word != want:
			return h, errNoTable
		}
	}
	for d.More() {
		field, err := d.Token()
		if err != nil {
			return h, errCutOff
		}
		switch field {
		case "metadata":
			err = d.Decode(&h)
		case "columnDefinitions":
			err = t.name(d)
		case "rows":
			err = t.rows(d, each)
		default:
			err = d.Decode(new(json.RawMessage))
		}
		if errors.Is(err, errNewColumns) {
			return h, err
		}
		if err != nil {
			return h, errCutOff
		}
	}
	if _, err := d.Token(); err != nil {
		return h, errCutOff
	}
	return h, nil
}

func (t *table) name(d *json.Decoder) error {
	var columns []struct {
		Name string `json:"name"`
	}
	if err := d.Decode(&columns); err != nil || len(columns) == 0 {
		return err
	}
	t.columns = nil
	for _, c := range columns {
		t.columns = append(t.columns, c.Name)
	}
	if slices.ContainsFunc(t.needs, func(need string) bool { return !slices.Contains(t.columns, need) }) {
		return errNewColumns
	}
	return nil
}

func (t *table) rows(d *json.Decoder, each func(row)) error {
	if start, err := d.Token(); err != nil || start == nil {
		return err // A table without rows can have null there.
	}
	for d.More() {
		r := row{table: t}
		if err := d.Decode(&r); err != nil {
			return err
		}
		if len(t.columns) == 0 {
			return errNewColumns
		}
		each(r)
	}
	_, err := d.Token()
	return err
}
