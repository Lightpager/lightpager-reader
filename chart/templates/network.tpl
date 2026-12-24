{{- if .Values.networkPolicy.enabled }}
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: {{ .Release.Name }}
  namespace: {{ .Release.Namespace }}
  labels: { app.kubernetes.io/name: lightpager-reader, app.kubernetes.io/instance: {{ .Release.Name }} }
spec:
  podSelector:
    matchLabels: { app.kubernetes.io/name: lightpager-reader, app.kubernetes.io/instance: {{ .Release.Name }} }
  policyTypes: [Ingress, Egress]
  egress:
    - ports:
        - { protocol: UDP, port: 53 }
        - { protocol: TCP, port: 53 }
        {{- range .Values.networkPolicy.ports }}
        - { protocol: TCP, port: {{ . }} }
        {{- end }}
{{- end }}
