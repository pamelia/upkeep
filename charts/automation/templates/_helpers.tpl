{{- /* Return the immutable image for this target, or nothing when disabled.
       An explicit target flag takes precedence over the shared default. */ -}}
{{- define "upkeep.cuenvRunner" -}}
{{- $values := .values -}}
{{- $target := .target -}}
{{- $enabled := $values.cuenvPreflight -}}
{{- if hasKey $target "cuenvPreflight" -}}
  {{- $enabled = $target.cuenvPreflight -}}
{{- else if hasKey $target "cuenvRunnerImage" -}}
  {{- $enabled = true -}}
{{- end -}}
{{- if not (kindIs "bool" $enabled) }}{{ fail "cuenvPreflight must be a boolean" }}{{ end -}}
{{- $image := $values.cuenvRunnerImage -}}
{{- if hasKey $target "cuenvRunnerImage" -}}
  {{- $image = $target.cuenvRunnerImage -}}
  {{- if not $image }}{{ fail "empty target cuenvRunnerImage" }}{{ end -}}
{{- end -}}
{{- if and $image (not (regexMatch "^[^ ]+@sha256:[a-f0-9]{64}$" $image)) -}}
  {{- fail "pin the cuenv runner image by digest" -}}
{{- end -}}
{{- if $enabled -}}
  {{- if not $values.continuous }}{{ fail "cuenv preflight requires continuous mode" }}{{ end -}}
  {{- required "no pinned cuenv runner available in this chart, supply cuenvRunnerImage or use a release with a scanned runner" $image -}}
{{- end -}}
{{- end -}}

{{/* Keep GitHub-only jobs out of the cluster coordinator and its RBAC. */}}
{{- define "upkeep.github" -}}
{{- $github := false -}}
{{- $gitops := false -}}
{{- range .Values.targets -}}
  {{- $mode := "gitops" -}}
  {{- if hasKey . "mode" }}{{ $mode = .mode }}{{ end -}}
  {{- if eq $mode "gitops" -}}
    {{- $gitops = true -}}
  {{- else if has $mode (list "ci" "propose") -}}
    {{- $github = true -}}
  {{- else -}}
    {{- fail "unknown target mode" -}}
  {{- end -}}
{{- end -}}
{{- if and $github $gitops }}{{ fail "use separate releases for GitOps and GitHub-only targets" }}{{ end -}}
{{- if $github }}true{{ end -}}
{{- end -}}
