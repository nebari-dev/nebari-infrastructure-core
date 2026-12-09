{{- /*
Whether an add-on is installed. The user's `enabled` wins. Without it, the
infrastructure decides, through the `default` the add-on's template passes in.
Returns "true" or an empty string.
*/ -}}
{{- define "nebari-addons.enabled" -}}
{{- $user := index .root.Values .name | default dict -}}
{{- if hasKey $user "enabled" -}}
{{- if $user.enabled }}true{{ end -}}
{{- else if .default -}}
true
{{- end -}}
{{- end }}

{{- /*
The Application of one add-on. It installs an upstream chart with the values
NIC derived from the infrastructure (`values`), and the user's section for that
add-on merged over them. `required` lists the chart values that must be set
after that merge, by the infrastructure or by the user.

It has no hooks, no sync waves and no CreateNamespace option, so its sync is a
single step: a resource that fails to apply fails the sync, and the retry
policy applies it again. It has no finalizer either, so removing the
Application leaves what it installed running.
*/ -}}
{{- define "nebari-addons.application" -}}
{{- $root := .root -}}
{{- $name := .name -}}
{{- $user := index $root.Values .name | default dict -}}
{{- $values := mergeOverwrite (deepCopy .values) (omit $user "enabled" "chartVersion") -}}
{{- range $key, $source := .required -}}
{{- if empty (get $values $key) -}}
{{- fail (printf "%s is enabled but %s is not set. NIC sets it from infra.%s. Set %s.%s to install the add-on without it." $name $key $source $name $key) -}}
{{- end -}}
{{- end -}}
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: {{ .name }}
  namespace: {{ $root.Release.Namespace }}
  annotations:
    # Why this add-on is installed.
    nebari.dev/enabled-by: {{ ternary (printf "%s.enabled" .name) .reason (hasKey $user "enabled") | quote }}
spec:
  project: {{ $root.Values.project }}
  destination:
    name: {{ $root.Values.destination.name }}
    namespace: {{ .namespace }}
  source:
    repoURL: {{ .repoURL }}
    chart: {{ .chart }}
    targetRevision: {{ $user.chartVersion | default .version | quote }}
    helm:
      releaseName: {{ .name }}
      valuesObject:
        {{- $values | toYaml | nindent 8 }}
  {{- with .ignoreDifferences }}
  ignoreDifferences:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  syncPolicy:
    automated:
      prune: true
      selfHeal: true
    syncOptions:
      - ServerSideApply=true
      {{- if .ignoreDifferences }}
      - RespectIgnoreDifferences=true
      {{- end }}
    retry:
      limit: -1
      backoff:
        duration: 5s
        factor: 2
        maxDuration: 3m
{{- end }}
