# lightpager-reader

This chart installs one small program in your cluster. It tells [Lightpager](https://lightpager.com) which versions of your programs run there, so that an alert can name the commit behind it.

## Install it

Open **Integrations**, **Kubernetes** in Lightpager, and type the name that your alerts use for the cluster. The page then shows the whole command. You need the right to create roles for the whole cluster. The command ends with a line that begins with `lightpager:kubernetes`. Paste it into the page. Until then Lightpager keeps nothing, and the program sends nothing but the question whether it may send.

The command holds the token, so the token stays in the history of your shell, and Helm keeps it in its own record of the release. Whoever has it can only send messages to this one connection. A Secret of your own, made from a file and with its name in `tokenSecret`, keeps it out of both.

With Argo CD or Flux, take the one file that the page offers, or use this chart with such a Secret.

One cluster can tell two workspaces. Install the chart twice then, the second time with another name in place of `lightpager-reader`.

## What it may do

It may list replica sets, stateful sets, daemon sets, cron jobs and jobs, follow the changes of replica sets, and read the namespace `kube-system`, whose id tells your cluster from every other one. It can change nothing. It cannot read a secret, a config map, a pod or a log.

The right to list these workloads could show the environment values in them, and Kubernetes cannot hide a single field. So the program asks for the same tables that `kubectl get replicasets -o wide` shows. They have a column for images and none for environment values. Of an answer that is no table it reads nothing but its kind. A replica set also brings its annotations, and one of them can hold the file that somebody applied. The program keeps a few named fields and drops the rest while it reads.

## What it sends

It sends the names and the kinds of your workloads, their versions with times and numbers of pods, their images, and the commit when a deploy tool or a label names one. [The page of its source](https://github.com/Lightpager/lightpager-reader#what-it-sends) lists all of it. Each message stands in its log before it leaves, without the token and the address of the connection:

```sh
kubectl logs -n lightpager deployment/lightpager-reader
```

Other programs make jobs by the thousand, each with a name of its own, and those are left out. The program tells them by what stands behind the last hyphen: a number of three digits or more, five or more characters with a letter and a digit among them, or five characters as Kubernetes makes them up. So it leaves out `migrate-042` and `upgrade-mysql8`, and tells of `migrate-db`. The version of a cron job stands with the cron job. On Kubernetes 1.29 and older every job is left out, because the table does not say there whether one has ended.

The program takes no command from Lightpager and never updates itself. To update it, name the new version here:

```sh
helm upgrade lightpager-reader oci://ghcr.io/lightpager/charts/lightpager-reader --version <version> -n lightpager --reuse-values
```

With a registry of your own, copy the new image there first. Without it the old program stops and the new one cannot start. If your copy has a digest of its own, name the new one too, with `--set-string image.digest=<digest>`. Kubernetes follows the digest and not the version, so the old program would go on running under the new number.

With the one file, put the new image into it. The page of the release names the image with its digest.

## Take it away

```sh
helm uninstall lightpager-reader -n lightpager
```

Only the namespace `lightpager` stays, and a Secret of your own. Disconnect the cluster in Lightpager too, and its token ends.

## Values

`values.yaml` explains each one. These are for clusters with rules of their own:

| Value | What it is for |
|---|---|
| `image.registry`, `image.repository`, `image.pullSecret` | A registry of your own, the name of the image there, and the Secret that opens it. Copy the image there with `docker buildx imagetools create --tag <your registry>/lightpager-reader:<version> ghcr.io/lightpager/lightpager-reader:<version>`. Then it has all its platforms, and its digest stays the same. |
| `tokenSecret` | A Secret of your own that holds the token under the key `token`. |
| `proxy` | The way out through a proxy. Add its port to `networkPolicy.ports`. |
| `resources`, `nodeSelector`, `tolerations` | How much the pod may take, and on which machines it runs. |
| `networkPolicy.ports` | The ports that the program may reach. The API server of some clusters is on another one than 443 or 6443. |
