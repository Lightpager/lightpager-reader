# lightpager-reader

This small program runs in your Kubernetes cluster and tells [Lightpager](https://lightpager.com) which versions of your programs run there. When an alert opens, Lightpager can name the commit behind it.

You do not have to take our word for what it does. All of it is here, it imports nothing but Go's standard library, and it writes each message into its own log before the message leaves your cluster.

## What it may do

| Right in the whole cluster | What for |
|---|---|
| List replica sets, and follow their changes | To know which images run, since when, and what ran before |
| List stateful sets, daemon sets, cron jobs and jobs | The same for these. What ran before, it cannot tell for a cron job or a job |
| Read the namespace `kube-system` | Its id tells your cluster from every other one |

It can change nothing. It cannot read a secret, a config map, a pod or a log.

**One thing to know.** The right to list these workloads could also show the environment values in them, and Kubernetes cannot hide a single field. So the program asks for the same tables that `kubectl get replicasets -o wide` shows. They have a column for images and none for environment values. Of an answer that is no table it reads nothing but its kind.

A replica set comes with its labels and annotations, and so does one row of another kind in a namespace without a replica set. Such an annotation can hold the whole file that somebody applied, with its environment values. The program keeps only the few fields that `metadata` in `kubernetes.go` names, and drops the rest while it reads. Nothing of it is written or sent.

## What it sends

- The name of the cluster and of each namespace, and the name and the kind of each workload.
- The versions of a workload: their names, whether they run, when they came and since when they run, how many pods are wanted and ready, and the word of Kubernetes for the failure of a job, such as `FailureTarget`.
- The containers of a version, and their images with tag and digest.
- The commit that a deploy tool or a label names, which of the two it was, and the repository when the tool names one.
- How many workloads a whole report names, and which of the five lists the program may not read.
- With each message: the id of the namespace `kube-system`, the version of this program, and the token of the connection.

`runs/runs.go` holds the whole format, and its first lines say which part this program fills. Lightpager refuses a message with any other field.

```json
{
  "at": "2026-12-24T01:00:00Z",
  "services": [{
    "kind": "deployment", "name": "checkout-api", "place": { "cluster": "prod-eu", "namespace": "shop" },
    "versions": [{ "id": "checkout-api-7d9f", "state": "runs", "wanted": "2026-12-23T22:13:41Z", "since": "2026-12-23T22:14:03Z", "ready": 3, "copies": 3,
      "images": [{ "container": "app", "ref": "registry.example.com/shop/checkout-api:6ed549e" }] }]
  }]
}
```

To see what it has sent, all but the token and the address of the connection:

```sh
kubectl logs -n lightpager deployment/lightpager-reader
```

## What it never does

- It takes no command from Lightpager. Of an answer it reads the number, and nothing else.
- It never updates itself. A new version comes only when you install it.
- It opens no port, and nobody can reach it from outside.

## Install it

Open **Integrations**, **Kubernetes** in Lightpager. The page shows the whole command for your cluster. `chart/README.md` describes the values for clusters with a proxy, a registry of their own or a Secret of their own.

## Check what you install

The image and the chart are built and signed by `.github/workflows/release.yml` in this repository, and by nothing else. [cosign](https://github.com/sigstore/cosign) 3 checks that:

```sh
version=1.0.0
for what in lightpager-reader charts/lightpager-reader; do
  cosign verify "ghcr.io/lightpager/$what:$version" \
    --certificate-identity "https://github.com/Lightpager/lightpager-reader/.github/workflows/release.yml@refs/tags/v$version" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
done
```

The image holds two files: the program, and the list of certificate authorities that it trusts. The chart pins it by its digest. You can also build it yourself with `docker build .`.

## Report a weakness

See [SECURITY.md](SECURITY.md).

## License

Copyright 2026 Arcflux Inc. You may use this program under the [Apache License 2.0](LICENSE). Lightpager is a product of Arcflux Inc.
