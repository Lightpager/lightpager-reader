{{- $registry := .Values.image.registry | default (index .Chart.Annotations "lightpager.com/registry") }}
{{- $digest := .Values.image.digest | default (index .Chart.Annotations "lightpager.com/digest") }}
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ .Release.Name }}
  namespace: {{ .Release.Namespace }}
  labels: { app.kubernetes.io/name: lightpager-reader, app.kubernetes.io/instance: {{ .Release.Name }} }
spec:
  replicas: 1
  # Two programs of one cluster would tell everything twice.
  strategy: { type: Recreate }
  selector:
    matchLabels: { app.kubernetes.io/name: lightpager-reader, app.kubernetes.io/instance: {{ .Release.Name }} }
  template:
    metadata:
      labels: { app.kubernetes.io/name: lightpager-reader, app.kubernetes.io/instance: {{ .Release.Name }} }
    spec:
      serviceAccountName: {{ .Release.Name }}
      automountServiceAccountToken: true
      enableServiceLinks: false
      {{- if .Values.image.pullSecret }}
      imagePullSecrets: [{ name: {{ .Values.image.pullSecret }} }]
      {{- end }}
      nodeSelector: {{ toJson .Values.nodeSelector }}
      tolerations: {{ toJson .Values.tolerations }}
      securityContext:
        runAsNonRoot: true
        seccompProfile: { type: RuntimeDefault }
      containers:
        - name: reader
          image: "{{ required "The value image.registry is empty." $registry }}/{{ .Values.image.repository }}:{{ .Chart.AppVersion }}@{{ required "The value image.digest is empty." $digest }}"
          env:
            - name: LIGHTPAGER_WORKSPACE
              value: {{ .Values.workspace | quote }}
            - name: LIGHTPAGER_CLUSTER
              value: {{ required "The value cluster is empty. It is the name that your alerts use for this cluster." .Values.cluster | quote }}
            - name: LIGHTPAGER_ADDRESS
              value: {{ required "The value address is empty. Take the whole command from Lightpager, under Integrations, Kubernetes." .Values.address | quote }}
            - name: LIGHTPAGER_TOKEN_FILE
              value: /etc/lightpager/token
            {{- if .Values.proxy }}
            - name: HTTPS_PROXY
              value: {{ .Values.proxy | quote }}
            {{- end }}
          volumeMounts:
            - { name: token, mountPath: /etc/lightpager, readOnly: true }
          resources: {{ toJson .Values.resources }}
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities: { drop: [ALL] }
      volumes:
        - name: token
          secret: { secretName: {{ .Values.tokenSecret | default .Release.Name }} }
