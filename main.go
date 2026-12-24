// Command lightpager-reader runs in a customer's cluster of Kubernetes and tells Lightpager which versions of their programs run there. The chart
// lightpager-reader installs it. It imports the standard library and the package runs and nothing else, so that a customer can read all of it.
//
// Its role lets it list five kinds of workloads, follow the changes of one, and change nothing. The right to such a list could show environment values. So the
// program asks for tables, which have a column for images and none for these values, and of an answer that is no table it reads nothing but its kind. A replica
// set comes with all its labels and annotations, and one of them can hold the applied file with these values. The program keeps the fields that metadata and
// line name and drops everything else as it reads. What it sends is a runs.Report.
//
// Each message stands in its log before it leaves the cluster, without the token and the address of the connection. An answer of Kubernetes never does, because it can hold anything. The program takes no
// command: of an answer of Lightpager it reads the number and nothing else, and it never updates itself. So a version of it stays in some cluster for years,
// and Lightpager has to understand what it sends.
package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

// version stands in the header X-Lightpager-Program, and the chart has the same one.
const version = "1.0.0"

// The settings. The chart sets the first four. The others name places that Kubernetes fills in a pod, so that the program can also run beside a cluster.
const (
	addressEnv   = "LIGHTPAGER_ADDRESS"
	clusterEnv   = "LIGHTPAGER_CLUSTER"
	workspaceEnv = "LIGHTPAGER_WORKSPACE"
	tokenFileEnv = "LIGHTPAGER_TOKEN_FILE"

	kubernetesEnv          = "KUBERNETES_ADDRESS"
	kubernetesTokenFileEnv = "KUBERNETES_TOKEN_FILE" //nolint:gosec // It is the name of a setting.
	kubernetesCAFileEnv    = "KUBERNETES_CA_FILE"
)

type settings struct {
	// address is where Lightpager takes the messages of this one connection.
	address, tokenFile string
	// name is the one that the alerts use for the cluster.
	name, workspace string

	kubernetes, kubernetesTokenFile, kubernetesCAFile string
}

func readSettings(env func(string) string) (settings, error) {
	const account = "/var/run/secrets/kubernetes.io/serviceaccount/"
	s := settings{
		address: env(addressEnv), tokenFile: env(tokenFileEnv), name: env(clusterEnv), workspace: env(workspaceEnv),
		kubernetes:          env(kubernetesEnv),
		kubernetesTokenFile: cmp.Or(env(kubernetesTokenFileEnv), account+"token"),
		kubernetesCAFile:    cmp.Or(env(kubernetesCAFileEnv), account+"ca.crt"),
	}
	if host := env("KUBERNETES_SERVICE_HOST"); s.kubernetes == "" && host != "" {
		s.kubernetes = "https://" + net.JoinHostPort(host, cmp.Or(env("KUBERNETES_SERVICE_PORT"), "443"))
	}
	var problems []error
	if !safe(s.address) {
		problems = append(problems, errors.New(addressEnv+" holds no address that begins with https"))
	}
	if s.name == "" || s.tokenFile == "" {
		problems = append(problems, errors.New(clusterEnv+" or "+tokenFileEnv+" is not set"))
	}
	if !safe(s.kubernetes) {
		problems = append(problems, errors.New("the address of Kubernetes is not known, so set "+kubernetesEnv+" outside of a cluster"))
	}
	return s, errors.Join(problems...)
}

// safe says whether an address keeps a token secret on the way. One on the same machine needs no TLS for that.
func safe(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())
}

// program is the whole of it: one loop follows the replica sets, one asks for the four other kinds, and one tells Lightpager.
type program struct {
	settings
	log     *slog.Logger
	cluster *cluster
	// client opens a way to Kubernetes. It is a new one after each failure, because the certificate of the cluster can have changed.
	client     func() (*http.Client, error)
	lightpager *http.Client
	// sent is when the last message went out. Only tell uses it.
	sent time.Time
}

func main() { os.Exit(start()) }

func start() int {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With(slog.String("component", "lightpager-reader"))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	s, err := readSettings(os.Getenv)
	if err != nil {
		log.ErrorContext(ctx, "the program cannot start without its settings", slog.Any("error", err))
		return 1
	}
	(&program{
		settings: s, log: log, cluster: newCluster(s.name, log),
		client: func() (*http.Client, error) { return clusterClient(s.kubernetesCAFile) },
		// The default transport goes through the proxy that HTTPS_PROXY names.
		lightpager: &http.Client{CheckRedirect: noRedirect, Transport: http.DefaultTransport},
	}).run(ctx)
	return 0
}

func (p *program) run(ctx context.Context) {
	p.log.InfoContext(ctx, "this program tells Lightpager which versions run in the cluster. Every message that it sends stands in this log",
		slog.String("version", version), slog.String("workspace", p.workspace), slog.String("cluster", p.name))
	var loops sync.WaitGroup
	loops.Go(func() { p.again(ctx, "the replica sets cannot be read", p.followReplicaSets) })
	loops.Go(func() { p.again(ctx, "Kubernetes cannot be asked for the other workloads", p.askForParts) })
	loops.Go(func() { p.tell(ctx) })
	loops.Wait()
}

func (p *program) connect() (*kubernetes, error) {
	client, err := p.client()
	if err != nil {
		return nil, err
	}
	return &kubernetes{address: strings.TrimSuffix(p.kubernetes, "/"), tokenFile: p.kubernetesTokenFile, client: client}, nil
}

func (p *program) clusterID(ctx context.Context) (string, error) {
	k, err := p.connect()
	if err != nil {
		return "", err
	}
	defer k.client.CloseIdleConnections()
	return k.clusterID(ctx)
}

// again repeats do until the program ends. One that ends within a minute waits before the next try, and longer each time.
func (p *program) again(ctx context.Context, trouble string, do func(context.Context) error) {
	for wait := time.Second; ctx.Err() == nil; {
		started := time.Now()
		err := do(ctx)
		if err != nil && ctx.Err() == nil {
			p.log.WarnContext(ctx, trouble, slog.Any("error", err))
		}
		if time.Since(started) > time.Minute {
			wait = time.Second
			if err == nil {
				continue
			}
		}
		sleep(ctx, wait)
		wait = min(2*wait, time.Minute)
	}
}

// sleep answers false when the program ends before the time is over.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}
