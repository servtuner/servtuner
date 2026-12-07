{{- define "openaiMock.name" -}}openai-mock{{- end }}

{{- define "openaiMock.labels" -}}
app.kubernetes.io/name: {{ include "openaiMock.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "openaiMock.selectorLabels" -}}
app.kubernetes.io/name: {{ include "openaiMock.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "openaiMock.tlsEnabled" -}}{{ if .Values.tls.enabled }}true{{ end }}{{- end }}

{{- /* Client certificates are checked (required or optional), so the mock needs the client CA. */ -}}
{{- define "openaiMock.checksClientCerts" -}}{{ if and .Values.tls.enabled (ne .Values.tls.clientAuth "none") }}true{{ end }}{{- end }}

{{- define "openaiMock.tlsSecretName" -}}{{ include "openaiMock.name" . }}-tls{{- end }}

{{- define "openaiMock.serviceHost" -}}{{ include "openaiMock.name" . }}.{{ .Release.Namespace }}.svc{{- end }}

{{- /* LMCache and the PodMonitor, read with defaults: a release upgraded with --reuse-values from a chart before
       them has neither key, and keeps its old values without the new defaults. */ -}}
{{- define "openaiMock.lmcacheEnabled" -}}{{ if (.Values.lmcache | default dict).enabled }}true{{ end }}{{- end }}
{{- define "openaiMock.lmcacheSidecar" -}}{{ if and (include "openaiMock.lmcacheEnabled" .) (eq ((.Values.lmcache | default dict).placement | default "container") "sidecar") }}true{{ end }}{{- end }}
{{- define "openaiMock.lmcachePort" -}}{{ (.Values.lmcache | default dict).port | default 8090 | int }}{{- end }}
{{- define "openaiMock.podMonitorEnabled" -}}{{ if (.Values.podMonitor | default dict).enabled }}true{{ end }}{{- end }}
