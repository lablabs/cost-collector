{{/* Chart name. */}}
{{- define "cost-collector.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Fully qualified app name, max 63 characters. */}}
{{- define "cost-collector.fullname" -}}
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

{{- define "cost-collector.agent.fullname" -}}
{{- printf "%s-agent" (include "cost-collector.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "cost-collector.collector.fullname" -}}
{{- printf "%s-collector" (include "cost-collector.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "cost-collector.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Common labels. Call with (dict "ctx" . "component" "agent"). */}}
{{- define "cost-collector.labels" -}}
helm.sh/chart: {{ include "cost-collector.chart" .ctx }}
{{ include "cost-collector.selectorLabels" . }}
{{- if .ctx.Chart.AppVersion }}
app.kubernetes.io/version: {{ .ctx.Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .ctx.Release.Service }}
{{- with .ctx.Values.labels }}
{{ toYaml . }}
{{- end }}
{{- end }}

{{/* Selector labels. Call with (dict "ctx" . "component" "agent"). */}}
{{- define "cost-collector.selectorLabels" -}}
app.kubernetes.io/name: {{ include "cost-collector.name" .ctx }}
app.kubernetes.io/instance: {{ .ctx.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{- define "cost-collector.image" -}}
{{- if .Values.image.fullNameOverride }}
{{- .Values.image.fullNameOverride }}
{{- else }}
{{- printf "%s/%s:%s" .Values.image.registry .Values.image.repository (.Values.image.tag | default .Chart.AppVersion) }}
{{- end }}
{{- end }}

{{- define "cost-collector.agent.serviceAccountName" -}}
{{- if .Values.agent.serviceAccount.create }}
{{- default (include "cost-collector.agent.fullname" .) .Values.agent.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.agent.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "cost-collector.collector.serviceAccountName" -}}
{{- if .Values.collector.serviceAccount.create }}
{{- default (include "cost-collector.collector.fullname" .) .Values.collector.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.collector.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Validated mode. It fails on an unknown mode or a bad combination of values.
*/}}
{{- define "cost-collector.mode" -}}
{{- $mode := .Values.mode -}}
{{- if eq $mode "remote-nats" }}
{{- fail "mode remote-nats is added in part 2 (embedded NATS). Use local-grpc or remote-grpc." }}
{{- else if eq $mode "local-grpc" }}
{{- if not (and .Values.agent.enabled .Values.collector.enabled) }}
{{- fail "mode local-grpc runs the agent and the collector in one pod: set agent.enabled=true and collector.enabled=true, or use mode remote-grpc." }}
{{- end }}
{{- $ports := list (int .Values.collector.service.port) (int .Values.agent.health.port) }}
{{- if .Values.agent.metrics.enabled }}
{{- $ports = append $ports (int .Values.agent.metrics.port) }}
{{- end }}
{{- if ne (len $ports) (len (uniq $ports)) }}
{{- fail "mode local-grpc runs both containers in one pod: collector.service.port, agent.health.port and agent.metrics.port must differ." }}
{{- end }}
{{- else if eq $mode "remote-grpc" }}
{{- if .Values.agent.enabled }}
{{- if not .Values.agent.transport.collectorEndpoint }}
{{- fail "mode remote-grpc with agent.enabled=true needs agent.transport.collectorEndpoint." }}
{{- end }}
{{- if not (or .Values.agent.token.value .Values.agent.token.existingSecret) }}
{{- fail "mode remote-grpc with agent.enabled=true needs agent.token.value or agent.token.existingSecret." }}
{{- end }}
{{- if and .Values.agent.transport.caSecret.name (not .Values.agent.transport.tls) }}
{{- fail "agent.transport.caSecret needs agent.transport.tls=true." }}
{{- end }}
{{- end }}
{{- else }}
{{- fail (printf "mode %q is not valid: use local-grpc, remote-grpc or remote-nats." $mode) }}
{{- end }}
{{- $mode -}}
{{- end }}

{{/* Directory of the collector gRPC socket in local-grpc (a shared emptyDir). */}}
{{- define "cost-collector.local.socketDir" -}}
/run/cost
{{- end }}

{{/* gRPC endpoint of the collector socket in local-grpc. */}}
{{- define "cost-collector.local.grpcEndpoint" -}}
{{- printf "unix://%s/grpc.sock" (include "cost-collector.local.socketDir" .) }}
{{- end }}

{{/* Directory with the agent token and CA bundle in remote-grpc. */}}
{{- define "cost-collector.agent.secretDir" -}}
/var/run/cost-agent
{{- end }}

{{/* Name of the Secret with the agent token. */}}
{{- define "cost-collector.agent.tokenSecretName" -}}
{{- default (printf "%s-token" (include "cost-collector.agent.fullname" .)) .Values.agent.token.existingSecret }}
{{- end }}

{{/* Component label of the pod that runs the collector container. */}}
{{- define "cost-collector.collector.podComponent" -}}
{{- if eq (include "cost-collector.mode" .) "local-grpc" }}local{{ else }}collector{{ end }}
{{- end }}

{{/* Component label of the pod that runs the agent container. */}}
{{- define "cost-collector.agent.podComponent" -}}
{{- if eq (include "cost-collector.mode" .) "local-grpc" }}local{{ else }}agent{{ end }}
{{- end }}

{{/* The cost-agent container. */}}
{{- define "cost-collector.agent.container" -}}
{{- $mode := include "cost-collector.mode" . -}}
- name: cost-agent
  image: {{ include "cost-collector.image" . | quote }}
  imagePullPolicy: {{ .Values.image.pullPolicy }}
  command: ["/cost-agent"]
  args:
    - "--leader-elect={{ .Values.agent.leaderElection }}"
    - "--health-probe-bind-address=:{{ .Values.agent.health.port }}"
    - "--metrics-bind-address={{ if .Values.agent.metrics.enabled }}:{{ .Values.agent.metrics.port }}{{ else }}0{{ end }}"
    - "--zap-devel={{ .Values.agent.log.devel }}"
    - "--zap-encoder={{ .Values.agent.log.encoder }}"
    - "--zap-log-level={{ .Values.agent.log.level }}"
    - "--transport=grpc"
    {{- if eq $mode "local-grpc" }}
    - "--collector-endpoint={{ include "cost-collector.local.grpcEndpoint" . }}"
    {{- else }}
    - "--collector-endpoint={{ .Values.agent.transport.collectorEndpoint }}"
    - "--collector-tls={{ .Values.agent.transport.tls }}"
    - "--collector-token-file={{ include "cost-collector.agent.secretDir" . }}/token"
    {{- if .Values.agent.transport.caSecret.name }}
    - "--collector-ca-file={{ include "cost-collector.agent.secretDir" . }}/ca.crt"
    {{- end }}
    {{- end }}
    - "--send-interval={{ .Values.agent.transport.sendInterval }}"
    {{- with .Values.agent.clusterName }}
    - "--cluster-name={{ . }}"
    {{- end }}
    {{- range .Values.agent.extraArgs }}
    - {{ . | quote }}
    {{- end }}
  {{- with .Values.agent.extraEnv }}
  env:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  ports:
    - name: http-health
      containerPort: {{ .Values.agent.health.port }}
      protocol: TCP
    {{- if .Values.agent.metrics.enabled }}
    - name: http-metrics
      containerPort: {{ .Values.agent.metrics.port }}
      protocol: TCP
    {{- end }}
  livenessProbe:
    httpGet:
      path: /healthz
      port: http-health
  readinessProbe:
    httpGet:
      path: /readyz
      port: http-health
  volumeMounts:
    {{- if eq $mode "local-grpc" }}
    - name: socket
      mountPath: {{ include "cost-collector.local.socketDir" . }}
    {{- else }}
    - name: collector-auth
      mountPath: {{ include "cost-collector.agent.secretDir" . }}
      readOnly: true
    {{- end }}
  {{- with .Values.agent.securityContext }}
  securityContext:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with .Values.agent.resources }}
  resources:
    {{- toYaml . | nindent 4 }}
  {{- end }}
{{- end }}

{{/* The cost-collector container. */}}
{{- define "cost-collector.collector.container" -}}
{{- $mode := include "cost-collector.mode" . -}}
- name: cost-collector
  image: {{ include "cost-collector.image" . | quote }}
  imagePullPolicy: {{ .Values.image.pullPolicy }}
  command: ["/cost-collector"]
  args:
    - "--log-level={{ .Values.collector.log.level }}"
    - "--log-format={{ .Values.collector.log.format }}"
    - serve
    - "--listen-address=:{{ .Values.collector.service.port }}"
    {{- if eq $mode "local-grpc" }}
    - "--grpc-listen={{ include "cost-collector.local.grpcEndpoint" . }}"
    {{- else }}
    - "--grpc-listen=tcp://:{{ .Values.collector.grpc.port }}"
    {{- end }}
    {{- range .Values.collector.extraArgs }}
    - {{ . | quote }}
    {{- end }}
  {{- with .Values.collector.extraEnv }}
  env:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  ports:
    - name: http
      containerPort: {{ .Values.collector.service.port }}
      protocol: TCP
    {{- if ne $mode "local-grpc" }}
    - name: grpc
      containerPort: {{ .Values.collector.grpc.port }}
      protocol: TCP
    {{- end }}
  livenessProbe:
    httpGet:
      path: /healthz
      port: http
    {{- with .Values.collector.livenessProbe }}
    {{- toYaml . | nindent 4 }}
    {{- end }}
  readinessProbe:
    httpGet:
      path: /readyz
      port: http
    {{- with .Values.collector.readinessProbe }}
    {{- toYaml . | nindent 4 }}
    {{- end }}
  {{- if eq $mode "local-grpc" }}
  volumeMounts:
    - name: socket
      mountPath: {{ include "cost-collector.local.socketDir" . }}
  {{- end }}
  {{- with .Values.collector.securityContext }}
  securityContext:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with .Values.collector.resources }}
  resources:
    {{- toYaml . | nindent 4 }}
  {{- end }}
{{- end }}

{{/*
Ingress to one port of the collector Service.
Call with (dict "ctx" . "name" <name> "ingress" <ingress values> "portName" "http|grpc").
*/}}
{{- define "cost-collector.collector.ingress" -}}
{{- $svc := include "cost-collector.collector.fullname" .ctx -}}
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: {{ .name }}
  labels:
    {{- include "cost-collector.labels" (dict "ctx" .ctx "component" "collector") | nindent 4 }}
  {{- with .ingress.annotations }}
  annotations:
    {{- toYaml . | nindent 4 }}
  {{- end }}
spec:
  {{- with .ingress.className }}
  ingressClassName: {{ . }}
  {{- end }}
  {{- with .ingress.tls }}
  tls:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  rules:
    {{- range .ingress.hosts }}
    - host: {{ . | quote }}
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: {{ $svc }}
                port:
                  name: {{ $.portName }}
    {{- end }}
{{- end }}
