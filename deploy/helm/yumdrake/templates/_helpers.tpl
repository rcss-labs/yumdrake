{{/*
Shared helpers. Every template takes its names, labels, images, database URLs,
secret references and security contexts from here, so the rules (namespace,
app/env/owner labels, pinned images, secrets only from existing Secrets) hold
in one place.
*/}}

{{/* <release>-yumdrake, or the release name when it already says yumdrake. At most 40 characters, so component names fit. */}}
{{- define "yumdrake.fullname" -}}
{{- if contains "yumdrake" .Release.Name -}}
{{- .Release.Name | trunc 40 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-yumdrake" .Release.Name | trunc 40 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{/* <fullname>-<component>. Call with (dict "root" $ "component" "orchestrator"). */}}
{{- define "yumdrake.componentName" -}}
{{- printf "%s-%s" (include "yumdrake.fullname" .root) .component -}}
{{- end -}}

{{/* The selector labels of one component. Call with (dict "root" $ "component" "runner"). */}}
{{- define "yumdrake.selectorLabels" -}}
app.kubernetes.io/name: yumdrake
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{/* Every label of one component's resources: the selector labels, the chart labels and app, env and owner. */}}
{{- define "yumdrake.labels" -}}
{{ include "yumdrake.selectorLabels" . }}
app.kubernetes.io/part-of: yumdrake
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .root.Chart.Name .root.Chart.Version | replace "+" "_" }}
app: yumdrake
env: {{ .root.Values.env | quote }}
owner: {{ .root.Values.owner | quote }}
{{- end -}}

{{/* The image of one component: [<registry>/]yumdrake-<component>:<tag>. */}}
{{- define "yumdrake.image" -}}
{{- $v := .root.Values.image -}}
{{- if $v.registry -}}
{{- printf "%s/yumdrake-%s:%s" (trimSuffix "/" $v.registry) .component $v.tag -}}
{{- else -}}
{{- printf "yumdrake-%s:%s" .component $v.tag -}}
{{- end -}}
{{- end -}}

{{/* A database URL with no password. Call with (dict "root" $ "user" "yumdrake_runner"). */}}
{{- define "yumdrake.databaseURL" -}}
{{- $d := .root.Values.database -}}
{{- printf "postgres://%s@%s:%v/%s?sslmode=%s" .user $d.host $d.port $d.name $d.sslmode -}}
{{- end -}}

{{/*
One env entry read from an existing Secret. Call with
(dict "name" "PGPASSWORD" "secret" "yumdrake-runner" "key" "PGPASSWORD")
and "optional" true for a key that may be absent. Renders a list item.
*/}}
{{- define "yumdrake.secretEnv" -}}
- name: {{ .name }}
  valueFrom:
    secretKeyRef:
      name: {{ .secret | quote }}
      key: {{ .key | default .name }}
      {{- if .optional }}
      optional: true
      {{- end }}
{{- end -}}

{{/*
The env entries the orchestrator, the runners and the migrate Job share (not the
assistant): Valkey, secrets mode, log level, AWS and the workspace bucket.
Renders list items. Call with the root context.
*/}}
{{- define "yumdrake.commonEnv" -}}
- name: YUMDRAKE_VALKEY_ADDR
  value: {{ .Values.valkey.addr | quote }}
- name: YUMDRAKE_VALKEY_TLS
  value: {{ .Values.valkey.tls | toString | quote }}
{{- if .Values.valkey.keyPrefix }}
- name: YUMDRAKE_VALKEY_KEY_PREFIX
  value: {{ .Values.valkey.keyPrefix | quote }}
{{- end }}
- name: YUMDRAKE_SECRETS_MODE
  value: {{ .Values.secrets.mode | quote }}
{{- if eq .Values.secrets.mode "kms" }}
- name: YUMDRAKE_KMS_KEY_ID
  value: {{ .Values.secrets.kmsKeyId | quote }}
{{- end }}
- name: YUMDRAKE_LOG_LEVEL
  value: {{ .Values.logLevel | quote }}
{{- if .Values.aws.region }}
- name: AWS_REGION
  value: {{ .Values.aws.region | quote }}
{{- end }}
{{- if .Values.aws.endpointURL }}
- name: AWS_ENDPOINT_URL
  value: {{ .Values.aws.endpointURL | quote }}
- name: YUMDRAKE_AWS_ENDPOINT_URL
  value: {{ .Values.aws.endpointURL | quote }}
{{- end }}
{{- if .Values.workspaceBucket }}
- name: YUMDRAKE_WORKSPACE_BUCKET
  value: {{ .Values.workspaceBucket | quote }}
{{- end }}
{{- end -}}

{{/*
The env entries the orchestrator and the migrate Job share: the orchestrator's
settings that migrate loads too (it reads the orchestrator's configuration).
Renders list items. Call with the root context.
*/}}
{{- define "yumdrake.orchestratorSettingsEnv" -}}
- name: YUMDRAKE_PUBLIC_URL
  value: {{ .Values.publicURL | quote }}
- name: YUMDRAKE_HTTP_ADDR
  value: ":8080"
{{- if .Values.orchestrator.logBucket }}
- name: YUMDRAKE_LOG_BUCKET
  value: {{ .Values.orchestrator.logBucket | quote }}
{{- end }}
{{- if .Values.metrics.outputs }}
- name: YUMDRAKE_METRICS
  value: {{ join "," .Values.metrics.outputs | quote }}
{{- end }}
{{- end -}}

{{/*
The orchestrator's local secret keys from a Secret, when secrets.mode is local.
Call with (dict "root" $ "secret" "<name>"). Renders list items or nothing.
*/}}
{{- define "yumdrake.orchestratorLocalKeysEnv" -}}
{{- if eq .root.Values.secrets.mode "local" }}
{{ include "yumdrake.secretEnv" (dict "name" "YUMDRAKE_LOCAL_SECRET_KEY" "secret" .secret) }}
{{ include "yumdrake.secretEnv" (dict "name" "YUMDRAKE_LOCAL_SHARED_SECRET_KEY" "secret" .secret) }}
{{ include "yumdrake.secretEnv" (dict "name" "YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY" "secret" .secret) }}
{{- end }}
{{- end -}}

{{/* "true" when the prometheus output is on, else empty. */}}
{{- define "yumdrake.prometheusEnabled" -}}
{{- if has "prometheus" .Values.metrics.outputs -}}true{{- end -}}
{{- end -}}

{{/* The in-cluster URL of the orchestrator's Service. */}}
{{- define "yumdrake.orchestratorURL" -}}
{{- printf "http://%s.%s.svc:%v" (include "yumdrake.componentName" (dict "root" . "component" "orchestrator")) .Release.Namespace .Values.orchestrator.service.port -}}
{{- end -}}

{{/* The in-cluster URL of the assistant's Service. */}}
{{- define "yumdrake.assistantURL" -}}
{{- printf "http://%s.%s.svc:%v" (include "yumdrake.componentName" (dict "root" . "component" "assistant")) .Release.Namespace .Values.assistant.service.port -}}
{{- end -}}

{{/* The ServiceAccount name of one component. Call with (dict "root" $ "component" "runner"). */}}
{{- define "yumdrake.serviceAccountName" -}}
{{- $sa := (index .root.Values .component).serviceAccount -}}
{{- if $sa.create -}}
{{- $sa.name | default (include "yumdrake.componentName" .) -}}
{{- else -}}
{{- $sa.name | default "default" -}}
{{- end -}}
{{- end -}}

{{/* The pod security context of every pod: the images' nonroot user (65532). */}}
{{- define "yumdrake.podSecurityContext" -}}
runAsNonRoot: true
runAsUser: 65532
runAsGroup: 65532
fsGroup: 65532
seccompProfile:
  type: RuntimeDefault
{{- end -}}

{{/* The security context of every container. */}}
{{- define "yumdrake.containerSecurityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop:
    - ALL
{{- end -}}

{{/* imagePullSecrets of a pod spec, or nothing. */}}
{{- define "yumdrake.imagePullSecrets" -}}
{{- with .Values.imagePullSecrets }}
imagePullSecrets:
{{- range . }}
  - name: {{ . | quote }}
{{- end }}
{{- end }}
{{- end -}}

{{/* Fails the render when a required value is missing or wrong. Included by templates/validate.yaml. */}}
{{- define "yumdrake.validate" -}}
{{- $v := .Values -}}
{{- $_ := required "env is required: the env label of every resource, such as prod" $v.env -}}
{{- $_ := required "owner is required: the owner label of every resource, the team that runs this install" $v.owner -}}
{{- $_ := required "image.tag is required: an exact release tag such as v1.2.3" $v.image.tag -}}
{{- if eq (lower (toString $v.image.tag)) "latest" -}}
{{- fail "image.tag must be an exact release tag such as v1.2.3, never latest" -}}
{{- end -}}
{{- $_ := required "publicURL is required: the address people open, such as https://yumdrake.example.com" $v.publicURL -}}
{{- $_ := required "database.host is required: the PostgreSQL host" $v.database.host -}}
{{- $_ := required "valkey.addr is required: Valkey as host:port" $v.valkey.addr -}}
{{- if not (has $v.secrets.mode (list "local" "kms")) -}}
{{- fail "secrets.mode must be local or kms" -}}
{{- end -}}
{{- if eq $v.secrets.mode "kms" -}}
{{- $_ := required "secrets.kmsKeyId is required when secrets.mode is kms" $v.secrets.kmsKeyId -}}
{{- end -}}
{{- if not (has $v.runner.artifacts.store (list "bucket" "emptyDir")) -}}
{{- fail "runner.artifacts.store must be bucket or emptyDir" -}}
{{- end -}}
{{- if eq $v.runner.artifacts.store "bucket" -}}
{{- $_ := required "runner.artifacts.bucket is required when runner.artifacts.store is bucket" $v.runner.artifacts.bucket -}}
{{- end -}}
{{- /* extraEnv entries are appended after the chart's own, so a repeated name would override the Secret reference; and a secret must never be an inline value. */ -}}
{{- $reservedEnv := dict
  "orchestrator" (list "PGPASSWORD" "YUMDRAKE_DATABASE_URL" "YUMDRAKE_VALKEY_PASSWORD" "YUMDRAKE_LOCAL_SECRET_KEY" "YUMDRAKE_LOCAL_SHARED_SECRET_KEY" "YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY" "YUMDRAKE_ASSISTANT_SHARED_KEY" "YUMDRAKE_METRICS_TOKEN")
  "runner" (list "PGPASSWORD" "YUMDRAKE_DATABASE_URL" "YUMDRAKE_VALKEY_PASSWORD" "YUMDRAKE_LOCAL_SHARED_SECRET_KEY" "YUMDRAKE_LOCAL_RUNNER_SECRET_KEY")
  "assistant" (list "PGPASSWORD" "YUMDRAKE_ASSISTANT_DATABASE_URL" "YUMDRAKE_ASSISTANT_SHARED_KEY" "YUMDRAKE_ASSISTANT_ANTHROPIC_API_KEY" "YUMDRAKE_ASSISTANT_OPENAI_API_KEY" "YUMDRAKE_ASSISTANT_GEMINI_API_KEY") -}}
{{- range $component, $reserved := $reservedEnv -}}
{{- range (index $v $component).extraEnv -}}
{{- if has .name $reserved -}}
{{- fail (printf "%s.extraEnv sets %s, which the chart already sets from the %s Secret or the database settings; remove it from extraEnv" $component .name $component) -}}
{{- end -}}
{{- if and (hasKey . "value") (not (has .name (list "YUMDRAKE_SECRETS_MODE" "YUMDRAKE_SECRETS_ACCOUNT" "YUMDRAKE_SECRETS_PREFIX"))) (regexMatch "PASSWORD|SECRET|TOKEN|SHARED_KEY|API_KEY|PUBLIC_KEY" .name) -}}
{{- fail (printf "%s.extraEnv sets %s as an inline value; a secret goes through valueFrom.secretKeyRef from a Kubernetes Secret" $component .name) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
