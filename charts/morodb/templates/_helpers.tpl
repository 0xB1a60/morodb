{{- define "morodb.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "morodb.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "morodb.headlessName" -}}
{{- printf "%s-headless" (include "morodb.fullname" . | trunc 54 | trimSuffix "-") }}
{{- end }}

{{- define "morodb.selectorLabels" -}}
app.kubernetes.io/name: {{ include "morodb.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "morodb.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "morodb.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "morodb.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "morodb.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "morodb.secretName" -}}
{{- default (include "morodb.fullname" .) .Values.objectStorage.existingSecret }}
{{- end }}

{{/* the check of a probe, over gRPC when HTTP is disabled */}}
{{- define "morodb.probe" -}}
{{- if .root.Values.http.enabled -}}
httpGet:
  path: {{ .path }}
  port: http
{{- else -}}
grpc:
  port: {{ .root.Values.grpc.port }}
{{- end }}
{{- end }}

{{- define "morodb.servicePorts" -}}
{{- if .Values.http.enabled }}
- name: http
  port: {{ .Values.http.port }}
  targetPort: http
  protocol: TCP
{{- end }}
{{- if .Values.grpc.enabled }}
- name: grpc
  port: {{ .Values.grpc.port }}
  targetPort: grpc
  protocol: TCP
  appProtocol: kubernetes.io/h2c
{{- end }}
{{- end }}
