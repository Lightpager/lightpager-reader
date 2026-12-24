{{- if not .Values.tokenSecret }}
apiVersion: v1
kind: Secret
metadata:
  name: {{ .Release.Name }}
  namespace: {{ .Release.Namespace }}
  labels: { app.kubernetes.io/name: lightpager-reader, app.kubernetes.io/instance: {{ .Release.Name }} }
stringData:
  token: {{ required "The value token is empty. Take the whole command from Lightpager, under Integrations, Kubernetes." .Values.token | quote }}
{{- end }}
