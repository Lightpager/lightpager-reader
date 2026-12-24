# lightpager-reader

This chart installs one small program in your cluster. It tells [Lightpager](https://lightpager.com) which versions of your programs run there, so that an alert can name the commit behind it.

## Install it

Open **Integrations**, **Kubernetes** in Lightpager, and type the name that your alerts use for the cluster. The page then shows the whole command. You need the right to create roles for the whole cluster. The command ends with a line that begins with `lightpager:kubernetes`. Paste it into the page. Until then Lightpager keeps nothing, and the program sends nothing but the question whether it may send.

With Argo CD or Flux, take the one file that the page offers, or use this chart with a Secret of your own and its name in `tokenSecret`.

One cluster can tell two workspaces. Install the chart twice then, the second time with another name in place of `lightpager-reader`.

## What it may do

It may list replica sets, stateful sets, daemon sets, cron jobs and jobs, and read the namespace `kube-system`, whose id tells your cluster from every other one. It can change nothing. It cannot read a secret, a config map, a pod or a log.

The right to list these workloads could show the environment values in them, and Kubernetes cannot hide a single field. So the program asks for the same tables that `kubectl get replicasets -o wide` shows. They have a column for images and none for environment values. It reads nothing of an answer that is no table.

## What it sends

It sends the names of the cluster, the namespaces, the workloads, the versions and the containers, the images with their tags, how many pods are wanted and ready, and times. When a deploy tool or a label names a commit, it sends that too. It sends nothing else, and each message stands in its log before it leaves:

```sh
kubectl logs -n lightpager deployment/lightpager-reader
```

A job whose name ends in a long number or in random letters is left out, because another program makes such jobs by the thousand. The version of a cron job stands with the cron job. On Kubernetes 1.29 and older every job is left out, because the table does not say there whether one has ended.

The program takes no command from Lightpager and never updates itself. To update it, run `helm upgrade` with a newer version of this chart.

## Take it away

```sh
helm uninstall lightpager-reader -n lightpager
```

## Values

`values.yaml` explains each one. These are for clusters with rules of their own:

| Value | What it is for |
|---|---|
| `image.registry`, `image.pullSecret` | A registry of your own. Copy the image there. Its digest stays the same. |
| `tokenSecret` | A Secret of your own that holds the token under the key `token`. |
| `proxy` | The way out through a proxy. Add its port to `networkPolicy.ports`. |
| `networkPolicy.ports` | The ports that the program may reach. The API server of some clusters is on another one than 443 or 6443. |
