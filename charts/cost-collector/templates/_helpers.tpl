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

{{/*
Image reference of one component. Call it with (dict "root" $ "image" .Values.<component>.image).
The component fullNameOverride wins. Else the shared registry and tag apply to the component repository.
*/}}
{{- define "cost-collector.image" -}}
{{- $root := .root -}}
{{- if .image.fullNameOverride }}
{{- .image.fullNameOverride }}
{{- else }}
{{- printf "%s/%s:%s" $root.Values.image.registry .image.repository ($root.Values.image.tag | default $root.Chart.AppVersion) }}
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
{{- if or .Values.image.repository .Values.image.fullNameOverride }}
{{- fail "image.repository and image.fullNameOverride are removed: the agent and the collector have separate images. Use agent.image and collector.image." }}
{{- end }}
{{- if eq $mode "remote-nats" }}
{{- if .Values.collector.enabled }}
{{- if not (or .Values.collector.nats.issuerSeed.value .Values.collector.nats.issuerSeed.existingSecret) }}
{{- fail "mode remote-nats with collector.enabled=true needs collector.nats.issuerSeed.value or collector.nats.issuerSeed.existingSecret (create a development seed with `cost-collector dev-issuer-seed`)." }}
{{- end }}
{{- if and .Values.collector.nats.websocket.ingress.enabled (not .Values.collector.nats.websocket.enabled) }}
{{- fail "collector.nats.websocket.ingress needs collector.nats.websocket.enabled=true." }}
{{- end }}
{{- include "cost-collector.collector.validateAuth" . }}
{{- end }}
{{- if .Values.agent.enabled }}
{{- $url := .Values.agent.transport.natsUrl }}
{{- if not $url }}
{{- fail "mode remote-nats with agent.enabled=true needs agent.transport.natsUrl." }}
{{- end }}
{{- if not (or .Values.agent.token.value .Values.agent.token.existingSecret) }}
{{- fail "mode remote-nats with agent.enabled=true needs agent.token.value or agent.token.existingSecret." }}
{{- end }}
{{- $allWss := true }}
{{- range $u := splitList "," $url }}
{{- $u = trim $u }}
{{- if contains "@" $u }}
{{- fail "agent.transport.natsUrl must not contain user info: the agent sends agent.token as the NATS token." }}
{{- end }}
{{- if not (regexMatch "^(nats|ws|wss)://[^/:]+" $u) }}
{{- fail "agent.transport.natsUrl must use nats://, ws:// or wss://<host>:<port>. The embedded NATS server has no tls:// listener." }}
{{- end }}
{{- if not (hasPrefix "wss://" $u) }}
{{- $allWss = false }}
{{- end }}
{{- end }}
{{- if .Values.agent.transport.tls }}
{{- fail "agent.transport.tls is not used in mode remote-nats: use a wss:// agent.transport.natsUrl." }}
{{- end }}
{{- if and .Values.agent.transport.caSecret.name (not $allWss) }}
{{- fail "agent.transport.caSecret in mode remote-nats needs a wss:// agent.transport.natsUrl." }}
{{- end }}
{{- end }}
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
{{- if .Values.collector.enabled }}
{{- include "cost-collector.collector.validateAuth" . }}
{{- end }}
{{- if and .Values.collector.enabled (gt (int .Values.collector.replicaCount) 1) (not (or .Values.collector.nats.issuerSeed.value .Values.collector.nats.issuerSeed.existingSecret)) }}
{{- fail "mode remote-grpc with collector.replicaCount > 1 needs collector.nats.issuerSeed.value or collector.nats.issuerSeed.existingSecret: the NATS route password comes from the seed (create a development seed with `cost-collector dev-issuer-seed`)." }}
{{- end }}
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
{{- if and .Values.collector.enabled (ne $mode "local-grpc") }}
{{- if lt (int .Values.collector.replicaCount) 1 }}
{{- fail (printf "mode %s needs collector.replicaCount >= 1." $mode) }}
{{- end }}
{{- $replicas := int (include "cost-collector.collector.natsStreamReplicas" .) }}
{{- if not (has $replicas (list 1 3 5)) }}
{{- fail (printf "collector.nats.streamReplicas=%d is not valid: use 1, 3 or 5." $replicas) }}
{{- end }}
{{- if gt $replicas (int .Values.collector.replicaCount) }}
{{- fail (printf "collector.nats.streamReplicas=%d is larger than collector.replicaCount=%d." $replicas (int .Values.collector.replicaCount)) }}
{{- end }}
{{- end }}
{{- if and .Values.collector.enabled .Values.collector.pricing.enabled }}
{{- if not .Values.collector.pricing.regions }}
{{- fail "collector.pricing.enabled=true needs collector.pricing.regions." }}
{{- end }}
{{- if not .Values.collector.clickhouse.url }}
{{- fail "collector.pricing.enabled=true needs collector.clickhouse.url." }}
{{- end }}
{{- if contains "@" .Values.collector.clickhouse.url }}
{{- fail "collector.clickhouse.url must not contain user info: use collector.clickhouse.existingSecret or collector.clickhouse.username." }}
{{- end }}
{{- end }}
{{- $es := .Values.collector.clickhouse.externalSecret }}
{{- if and .Values.collector.enabled $es.enabled }}
{{- if not .Values.collector.clickhouse.url }}
{{- fail "collector.clickhouse.externalSecret needs collector.clickhouse.url." }}
{{- end }}
{{- if not $es.secret }}
{{- fail "collector.clickhouse.externalSecret.secret must name the AWS Secrets Manager secret of the serve user." }}
{{- end }}
{{- if not $es.region }}
{{- fail "collector.clickhouse.externalSecret.region must name the AWS region of the secrets." }}
{{- end }}
{{- end }}
{{- $mode -}}
{{- end }}

{{/*
Checks of the collector.auth values in remote-grpc and remote-nats. It prints nothing.
Exactly one JWK set source must be set.
*/}}
{{- define "cost-collector.collector.validateAuth" -}}
{{- $jwks := .Values.collector.auth.jwks }}
{{- $sources := 0 }}
{{- range $s := list $jwks.value $jwks.existingSecret $jwks.existingConfigMap $jwks.url }}
{{- if $s }}{{ $sources = add1 $sources }}{{ end }}
{{- end }}
{{- if eq $sources 0 }}
{{- fail (printf "mode %s with collector.enabled=true needs a public JWK set: set collector.auth.jwks.value, collector.auth.jwks.existingSecret, collector.auth.jwks.existingConfigMap or collector.auth.jwks.url (create a development key set with `cost-collector jwks generate`)." .Values.mode) }}
{{- end }}
{{- if gt $sources 1 }}
{{- fail "set only one of collector.auth.jwks.value, collector.auth.jwks.existingSecret, collector.auth.jwks.existingConfigMap and collector.auth.jwks.url." }}
{{- end }}
{{- if and $jwks.url (not (hasPrefix "https://" $jwks.url)) }}
{{- fail "collector.auth.jwks.url must use https://." }}
{{- end }}
{{- if and $jwks.caSecret (not $jwks.url) }}
{{- fail "collector.auth.jwks.caSecret needs collector.auth.jwks.url." }}
{{- end }}
{{- end }}

{{/* Name of the ConfigMap that the chart creates from collector.auth.jwks.value. */}}
{{- define "cost-collector.collector.jwksConfigMapName" -}}
{{- printf "%s-jwks" (include "cost-collector.collector.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Directory with the public JWK set file. */}}
{{- define "cost-collector.collector.jwksDir" -}}
/var/run/cost-collector/jwks
{{- end }}

{{/* Directory with the CA bundle for collector.auth.jwks.url. */}}
{{- define "cost-collector.collector.jwksCADir" -}}
/var/run/cost-collector/jwks-ca
{{- end }}

{{/*
The collector --auth-* arguments in remote-grpc and remote-nats. The source flag is always set.
The other flags are set only when the value differs from the flag default.
*/}}
{{- define "cost-collector.collector.authArgs" -}}
{{- $a := .Values.collector.auth -}}
{{- if $a.jwks.url }}
- "--auth-jwks-url={{ $a.jwks.url }}"
{{- if $a.jwks.caSecret }}
- "--auth-jwks-ca-file={{ include "cost-collector.collector.jwksCADir" . }}/{{ $a.jwks.caKey }}"
{{- end }}
{{- else }}
- "--auth-jwks-file={{ include "cost-collector.collector.jwksDir" . }}/{{ $a.jwks.key }}"
{{- end }}
{{- if ne (toString $a.jwks.refreshInterval) "15m" }}
- "--auth-jwks-refresh-interval={{ $a.jwks.refreshInterval }}"
{{- end }}
{{- if ne (toString $a.jwks.minRefreshInterval) "1m" }}
- "--auth-jwks-min-refresh-interval={{ $a.jwks.minRefreshInterval }}"
{{- end }}
{{- with $a.issuer }}
- {{ printf "--auth-issuer=%s" . | quote }}
{{- end }}
{{- with $a.audience }}
- {{ printf "--auth-audience=%s" . | quote }}
{{- end }}
{{- if ne $a.tenantClaim "tenant_id" }}
- "--auth-tenant-claim={{ $a.tenantClaim }}"
{{- end }}
{{- if ne $a.roleClaim "role" }}
- "--auth-role-claim={{ $a.roleClaim }}"
{{- end }}
{{- if ne $a.requiredRole "cost-agent" }}
- "--auth-required-role={{ $a.requiredRole }}"
{{- end }}
{{- $algs := join "," $a.algorithms }}
{{- if ne $algs "ES256,EdDSA,RS256" }}
- "--auth-algorithms={{ $algs }}"
{{- end }}
{{- if ne (toString $a.clockSkew) "1m" }}
- "--auth-clock-skew={{ $a.clockSkew }}"
{{- end }}
{{- end }}

{{/* The collector volume mounts of the JWK set file and the CA bundle (remote-grpc and remote-nats). */}}
{{- define "cost-collector.collector.authVolumeMounts" -}}
{{- $jwks := .Values.collector.auth.jwks -}}
{{- if $jwks.url }}
{{- if $jwks.caSecret }}
- name: jwks-ca
  mountPath: {{ include "cost-collector.collector.jwksCADir" . }}
  readOnly: true
{{- end }}
{{- else }}
# The whole directory is mounted (no subPath), so the kubelet can update the file.
- name: jwks
  mountPath: {{ include "cost-collector.collector.jwksDir" . }}
  readOnly: true
{{- end }}
{{- end }}

{{/* The collector volumes of the JWK set file and the CA bundle (remote-grpc and remote-nats). */}}
{{- define "cost-collector.collector.authVolumes" -}}
{{- $jwks := .Values.collector.auth.jwks -}}
{{- if $jwks.url }}
{{- if $jwks.caSecret }}
- name: jwks-ca
  secret:
    secretName: {{ $jwks.caSecret }}
    items:
      - key: {{ $jwks.caKey }}
        path: {{ $jwks.caKey }}
{{- end }}
{{- else if $jwks.existingSecret }}
- name: jwks
  secret:
    secretName: {{ $jwks.existingSecret }}
    items:
      - key: {{ $jwks.key }}
        path: {{ $jwks.key }}
{{- else }}
- name: jwks
  configMap:
    name: {{ default (include "cost-collector.collector.jwksConfigMapName" .) $jwks.existingConfigMap }}
    items:
      - key: {{ $jwks.key }}
        path: {{ $jwks.key }}
{{- end }}
{{- end }}

{{/* Pod annotation that restarts the collector pods when collector.auth.jwks.value changes. */}}
{{- define "cost-collector.collector.authPodAnnotations" -}}
checksum/jwks: {{ .Values.collector.auth.jwks.value | sha256sum }}
{{- end }}

{{/* "true" when the collector needs the NATS issuer seed: in remote-nats, or in remote-grpc with more than one pod (route password). */}}
{{- define "cost-collector.collector.needsIssuerSeed" -}}
{{- $mode := include "cost-collector.mode" . -}}
{{- if or (eq $mode "remote-nats") (and (eq $mode "remote-grpc") (gt (int .Values.collector.replicaCount) 1)) }}true{{ end }}
{{- end }}

{{/* "true" when the collector pods form one NATS cluster: a StatefulSet mode with more than one pod. */}}
{{- define "cost-collector.collector.natsRoutes" -}}
{{- if and (ne (include "cost-collector.mode" .) "local-grpc") (gt (int .Values.collector.replicaCount) 1) }}true{{ end }}
{{- end }}

{{/* Directory of the JetStream store. The collector always runs the embedded NATS server. */}}
{{- define "cost-collector.collector.natsStoreDir" -}}
/data/nats
{{- end }}

{{/* Replicas of the NATS ingest stream and job stream: the set value, or 3 when replicaCount >= 3, else 1. */}}
{{- define "cost-collector.collector.natsStreamReplicas" -}}
{{- if kindIs "invalid" .Values.collector.nats.streamReplicas }}
{{- if ge (int .Values.collector.replicaCount) 3 }}3{{ else }}1{{ end }}
{{- else }}
{{- int .Values.collector.nats.streamReplicas }}
{{- end }}
{{- end }}

{{/* Name of the headless Service of the collector StatefulSet (NATS routes) in remote-grpc and remote-nats. */}}
{{- define "cost-collector.collector.headlessName" -}}
{{- printf "%s-headless" (include "cost-collector.collector.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Name of the Service for the NATS client and WebSocket ports in remote-nats. */}}
{{- define "cost-collector.collector.natsServiceName" -}}
{{- printf "%s-nats" (include "cost-collector.collector.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Name of the ClusterIP Service for the NATS monitoring port in remote-nats. */}}
{{- define "cost-collector.collector.natsMonitorServiceName" -}}
{{- printf "%s-nats-monitor" (include "cost-collector.collector.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Name of the Secret with the NATS callout issuer seed. */}}
{{- define "cost-collector.collector.issuerSecretName" -}}
{{- default (printf "%s-issuer" (include "cost-collector.collector.fullname" .)) .Values.collector.nats.issuerSeed.existingSecret }}
{{- end }}

{{/* Directory with the NATS issuer seed (see cost-collector.collector.needsIssuerSeed). */}}
{{- define "cost-collector.collector.issuerDir" -}}
/var/run/cost-collector/issuer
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
  image: {{ include "cost-collector.image" (dict "root" . "image" .Values.agent.image) | quote }}
  imagePullPolicy: {{ .Values.image.pullPolicy }}
  command: ["/cost-agent"]
  args:
    - "--leader-elect={{ .Values.agent.leaderElection }}"
    - "--health-probe-bind-address=:{{ .Values.agent.health.port }}"
    - "--metrics-bind-address={{ if .Values.agent.metrics.enabled }}:{{ .Values.agent.metrics.port }}{{ else }}0{{ end }}"
    - "--zap-devel={{ .Values.agent.log.devel }}"
    - "--zap-encoder={{ .Values.agent.log.encoder }}"
    - "--zap-log-level={{ .Values.agent.log.level }}"
    {{- if eq $mode "remote-nats" }}
    - "--transport=nats"
    - "--nats-url={{ .Values.agent.transport.natsUrl }}"
    - "--collector-token-file={{ include "cost-collector.agent.secretDir" . }}/token"
    {{- if .Values.agent.transport.caSecret.name }}
    - "--collector-ca-file={{ include "cost-collector.agent.secretDir" . }}/ca.crt"
    {{- end }}
    {{- else if eq $mode "local-grpc" }}
    - "--transport=grpc"
    - "--collector-endpoint={{ include "cost-collector.local.grpcEndpoint" . }}"
    {{- else }}
    - "--transport=grpc"
    - "--collector-endpoint={{ .Values.agent.transport.collectorEndpoint }}"
    - "--collector-tls={{ .Values.agent.transport.tls }}"
    - "--collector-token-file={{ include "cost-collector.agent.secretDir" . }}/token"
    {{- if .Values.agent.transport.caSecret.name }}
    - "--collector-ca-file={{ include "cost-collector.agent.secretDir" . }}/ca.crt"
    {{- end }}
    {{- end }}
    - "--report-window={{ .Values.agent.report.window }}"
    - "--report-backfill-windows={{ .Values.agent.report.backfillWindows }}"
    {{- if and (ne $mode "local-grpc") (ne .Values.agent.token.tenantClaim "tenant_id") }}
    - "--token-tenant-claim={{ .Values.agent.token.tenantClaim }}"
    {{- end }}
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
  image: {{ include "cost-collector.image" (dict "root" . "image" .Values.collector.image) | quote }}
  imagePullPolicy: {{ .Values.image.pullPolicy }}
  command: ["/cost-collector"]
  args:
    - "--log-level={{ .Values.collector.log.level }}"
    - "--log-format={{ .Values.collector.log.format }}"
    - serve
    - "--listen-address=:{{ .Values.collector.service.port }}"
    {{- if eq $mode "local-grpc" }}
    - "--grpc-listen={{ include "cost-collector.local.grpcEndpoint" . }}"
    # One NATS node for the jobs, with its store on an emptyDir.
    - "--nats-server-name=local"
    - "--nats-store-dir={{ include "cost-collector.collector.natsStoreDir" . }}"
    - "--nats-stream-replicas=1"
    {{- else }}
    {{- $nats := .Values.collector.nats }}
    {{- if eq $mode "remote-grpc" }}
    - "--grpc-listen=tcp://:{{ .Values.collector.grpc.port }}"
    {{- else }}
    - "--nats-enabled=true"
    - "--nats-client-listen=:{{ $nats.clientPort }}"
    {{- if $nats.websocket.enabled }}
    - "--nats-websocket-listen=:{{ $nats.websocket.port }}"
    {{- end }}
    {{- end }}
    - "--nats-server-name=$(POD_NAME)"
    - "--nats-cluster-name={{ $nats.clusterName }}"
    {{- if include "cost-collector.collector.natsRoutes" . }}
    - "--nats-cluster-listen=:{{ $nats.clusterPort }}"
    {{- $sts := include "cost-collector.collector.fullname" . }}
    {{- $headless := include "cost-collector.collector.headlessName" . }}
    {{- range $i := until (int .Values.collector.replicaCount) }}
    - "--nats-routes=nats://{{ $sts }}-{{ $i }}.{{ $headless }}.{{ $.Release.Namespace }}.svc:{{ $nats.clusterPort }}"
    {{- end }}
    {{- end }}
    - "--nats-store-dir={{ include "cost-collector.collector.natsStoreDir" . }}"
    - "--nats-stream-replicas={{ include "cost-collector.collector.natsStreamReplicas" . }}"
    {{- if include "cost-collector.collector.needsIssuerSeed" . }}
    - "--nats-callout-issuer-seed-file={{ include "cost-collector.collector.issuerDir" . }}/seed"
    {{- end }}
    {{- if eq $mode "remote-nats" }}
    - "--nats-monitor-listen=:{{ $nats.monitorPort }}"
    {{- end }}
    {{- end }}
    {{- if ne $mode "local-grpc" }}
    {{- include "cost-collector.collector.authArgs" . | trim | nindent 4 }}
    {{- end }}
    {{- if .Values.collector.clickhouse.url }}
    {{- include "cost-collector.collector.clickhouseArgs" (dict "ctx" . "path" (include "cost-collector.collector.clickhouseDir" .) "username" .Values.collector.clickhouse.username "secret" (include "cost-collector.collector.clickhouseSecret" .)) | nindent 4 }}
    {{- end }}
    {{- with .Values.collector.pricing }}
    {{- if .enabled }}
    - "--pricing-enabled=true"
    {{- range .regions }}
    - "--pricing-regions={{ . }}"
    {{- end }}
    - "--pricing-spot-schedule={{ .spot.schedule }}"
    - "--pricing-spot-initial-lookback={{ .spot.initialLookback }}"
    {{- range .spot.productDescriptions }}
    - "--pricing-spot-product-descriptions={{ . }}"
    {{- end }}
    - "--pricing-ondemand-schedule={{ .onDemand.schedule }}"
    {{- range .onDemand.operatingSystems }}
    - "--pricing-ondemand-operating-systems={{ . }}"
    {{- end }}
    - "--pricing-ondemand-base-url={{ .onDemand.baseUrl }}"
    {{- with .ec2Endpoint }}
    - "--pricing-ec2-endpoint={{ . }}"
    {{- end }}
    - "--pricing-job-timeout={{ .jobTimeout }}"
    {{- end }}
    {{- end }}
    {{- range .Values.collector.extraArgs }}
    - {{ . | quote }}
    {{- end }}
  {{- if or (ne $mode "local-grpc") .Values.collector.extraEnv }}
  env:
    {{- if ne $mode "local-grpc" }}
    - name: POD_NAME
      valueFrom:
        fieldRef:
          fieldPath: metadata.name
    {{- end }}
    {{- with .Values.collector.extraEnv }}
    {{- toYaml . | nindent 4 }}
    {{- end }}
  {{- end }}
  ports:
    - name: http
      containerPort: {{ .Values.collector.service.port }}
      protocol: TCP
    {{- if eq $mode "remote-grpc" }}
    - name: grpc
      containerPort: {{ .Values.collector.grpc.port }}
      protocol: TCP
    {{- else if eq $mode "remote-nats" }}
    - name: client
      containerPort: {{ .Values.collector.nats.clientPort }}
      protocol: TCP
    {{- if .Values.collector.nats.websocket.enabled }}
    - name: websocket
      containerPort: {{ .Values.collector.nats.websocket.port }}
      protocol: TCP
    {{- end }}
    - name: monitor
      containerPort: {{ .Values.collector.nats.monitorPort }}
      protocol: TCP
    {{- end }}
    {{- if include "cost-collector.collector.natsRoutes" . }}
    - name: cluster
      containerPort: {{ .Values.collector.nats.clusterPort }}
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
  {{- $chSecret := and .Values.collector.clickhouse.url (include "cost-collector.collector.clickhouseSecret" .) }}
  volumeMounts:
    {{- if eq $mode "local-grpc" }}
    - name: socket
      mountPath: {{ include "cost-collector.local.socketDir" . }}
    # Writable JetStream store. The root filesystem stays read-only.
    - name: nats-store
      mountPath: {{ include "cost-collector.collector.natsStoreDir" . }}
    {{- else }}
    # Writable JetStream store. The root filesystem stays read-only.
    - name: data
      mountPath: /data
    {{- if include "cost-collector.collector.needsIssuerSeed" . }}
    - name: issuer-seed
      mountPath: {{ include "cost-collector.collector.issuerDir" . }}
      readOnly: true
    {{- end }}
    {{- with include "cost-collector.collector.authVolumeMounts" . | trim }}
    {{- . | nindent 4 }}
    {{- end }}
    {{- end }}
    {{- if $chSecret }}
    - name: clickhouse
      mountPath: {{ include "cost-collector.collector.clickhouseDir" . }}
      readOnly: true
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

{{/* Directory with the ClickHouse serve user files in the collector container. */}}
{{- define "cost-collector.collector.clickhouseDir" -}}
/etc/cost-collector/clickhouse
{{- end }}

{{/* Directory with the ClickHouse DDL user files in the init container migrate. */}}
{{- define "cost-collector.collector.clickhouseMigrateDir" -}}
/etc/cost-collector/clickhouse-migrate
{{- end }}

{{/*
Secret of the ClickHouse serve user: existingSecret. With externalSecret and no existingSecret,
the ExternalSecret target <collector fullname>-clickhouse.
*/}}
{{- define "cost-collector.collector.clickhouseSecret" -}}
{{- $ch := .Values.collector.clickhouse -}}
{{- if $ch.existingSecret -}}
{{- $ch.existingSecret -}}
{{- else if $ch.externalSecret.enabled -}}
{{- printf "%s-clickhouse" (include "cost-collector.collector.fullname" .) -}}
{{- end -}}
{{- end }}

{{/*
Secret of the ClickHouse DDL user: migrate.existingSecret. With externalSecret.migrateSecret and no
migrate.existingSecret, the ExternalSecret target <collector fullname>-clickhouse-migrate.
Else the Secret of the serve user.
*/}}
{{- define "cost-collector.collector.clickhouseMigrateSecret" -}}
{{- $ch := .Values.collector.clickhouse -}}
{{- if $ch.migrate.existingSecret -}}
{{- $ch.migrate.existingSecret -}}
{{- else if and $ch.externalSecret.enabled $ch.externalSecret.migrateSecret -}}
{{- printf "%s-clickhouse-migrate" (include "cost-collector.collector.fullname" .) -}}
{{- else -}}
{{- include "cost-collector.collector.clickhouseSecret" . -}}
{{- end -}}
{{- end }}

{{/* ServiceAccount of the External Secrets SecretStore: externalSecret.serviceAccount.name, else <collector ServiceAccount>-esm. */}}
{{- define "cost-collector.collector.esmServiceAccountName" -}}
{{- default (printf "%s-esm" (include "cost-collector.collector.serviceAccountName" .)) .Values.collector.clickhouse.externalSecret.serviceAccount.name }}
{{- end }}

{{/* True (non-empty) when the pod gets the init container migrate. */}}
{{- define "cost-collector.collector.clickhouseMigrate" -}}
{{- if and .Values.collector.clickhouse.url .Values.collector.clickhouse.migrate.enabled }}true{{ end }}
{{- end }}

{{/*
ClickHouse flags of serve and migrate, one list item for each flag.
Call with (dict "ctx" . "path" <mount path> "username" <plain user name> "secret" <Secret name>).
A plain user name replaces the username file. The files exist only with a Secret.
*/}}
{{- define "cost-collector.collector.clickhouseArgs" -}}
{{- $ch := .ctx.Values.collector.clickhouse -}}
- "--clickhouse-url={{ $ch.url }}"
- "--clickhouse-database={{ $ch.database }}"
{{- if .username }}
- "--clickhouse-username={{ .username }}"
{{- end }}
{{- if .secret }}
{{- if not .username }}
- "--clickhouse-username-file={{ .path }}/{{ $ch.usernameKey }}"
{{- end }}
- "--clickhouse-password-file={{ .path }}/{{ $ch.passwordKey }}"
{{- end }}
{{- end }}

{{/*
Secret volumes for ClickHouse. It adds the serve volume with the Secret and the migrate volume with the init container.
*/}}
{{- define "cost-collector.collector.clickhouseVolumes" -}}
{{- $ch := .Values.collector.clickhouse -}}
{{- $secret := include "cost-collector.collector.clickhouseSecret" . }}
{{- if and $ch.url $secret }}
- name: clickhouse
  secret:
    secretName: {{ $secret }}
    defaultMode: 0440
{{- end }}
{{- if and (include "cost-collector.collector.clickhouseMigrate" .) (include "cost-collector.collector.clickhouseMigrateSecret" .) }}
- name: clickhouse-migrate
  secret:
    secretName: {{ include "cost-collector.collector.clickhouseMigrateSecret" . }}
    defaultMode: 0440
{{- end }}
{{- end }}

{{/* The init container migrate: cost-collector migrate up with the DDL user. */}}
{{- define "cost-collector.collector.clickhouseMigrateInitContainer" -}}
{{- $secret := include "cost-collector.collector.clickhouseMigrateSecret" . -}}
- name: migrate
  image: {{ include "cost-collector.image" (dict "root" . "image" .Values.collector.image) | quote }}
  imagePullPolicy: {{ .Values.image.pullPolicy }}
  command: ["/cost-collector"]
  args:
    - "--log-level={{ .Values.collector.log.level }}"
    - "--log-format={{ .Values.collector.log.format }}"
    - migrate
    - up
    {{- include "cost-collector.collector.clickhouseArgs" (dict "ctx" . "path" (include "cost-collector.collector.clickhouseMigrateDir" .) "username" .Values.collector.clickhouse.migrate.username "secret" $secret) | nindent 4 }}
  {{- with .Values.collector.extraEnv }}
  env:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- if $secret }}
  volumeMounts:
    - name: clickhouse-migrate
      mountPath: {{ include "cost-collector.collector.clickhouseMigrateDir" . }}
      readOnly: true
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
Call with (dict "ctx" . "name" <name> "ingress" <ingress values> "portName" "http|grpc|websocket").
The optional key "service" selects another Service than the collector Service.
*/}}
{{- define "cost-collector.collector.ingress" -}}
{{- $svc := .service | default (include "cost-collector.collector.fullname" .ctx) -}}
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: {{ .name }}
  namespace: {{ .ctx.Release.Namespace }}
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
