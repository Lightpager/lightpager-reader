apiVersion: v1
kind: ServiceAccount
metadata:
  name: {{ .Release.Name }}
  namespace: {{ .Release.Namespace }}
  labels: { app.kubernetes.io/name: lightpager-reader, app.kubernetes.io/instance: {{ .Release.Name }} }
---
# The program can change nothing, and it can read no secret, no config map, no pod and no log.
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: {{ .Release.Name }}
  labels: { app.kubernetes.io/name: lightpager-reader, app.kubernetes.io/instance: {{ .Release.Name }} }
rules:
  - apiGroups: [apps]
    resources: [replicasets]
    verbs: [list, watch]
  - apiGroups: [apps]
    resources: [statefulsets, daemonsets]
    verbs: [list]
  - apiGroups: [batch]
    resources: [cronjobs, jobs]
    verbs: [list]
  # The id of this one namespace tells your cluster from every other one.
  - apiGroups: [""]
    resources: [namespaces]
    resourceNames: [kube-system]
    verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: {{ .Release.Name }}
  labels: { app.kubernetes.io/name: lightpager-reader, app.kubernetes.io/instance: {{ .Release.Name }} }
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: {{ .Release.Name }}
subjects:
  - kind: ServiceAccount
    name: {{ .Release.Name }}
    namespace: {{ .Release.Namespace }}
