{{- /* Convert a non-negative Go duration to seconds for the pod budget. */ -}}
{{- define "bonnyread.shutdownSeconds" -}}
{{- $key := index . 0 -}}
{{- $value := toString (index . 1) -}}
{{- $part := "[0-9]+(\\.[0-9]+)?(ns|us|µs|μs|ms|s|m|h)" -}}
{{- $scale := dict "ns" 0.000000001 "us" 0.000001 "µs" 0.000001 "μs" 0.000001 "ms" 0.001 "s" 1 "m" 60 "h" 3600 -}}
{{- $seconds := 0.0 -}}
{{- if ne $value "0" -}}
  {{- if not (regexMatch (printf "^(%s)+$" $part) $value) -}}
    {{- fail (printf "%s must be a non-negative duration such as 5s" $key) -}}
  {{- end -}}
  {{- range regexFindAll $part $value -1 -}}
    {{- $unit := regexFind "[^0-9.]+$" . -}}
    {{- $seconds = addf $seconds (mulf (trimSuffix $unit . | float64) (index $scale $unit)) -}}
  {{- end -}}
{{- end -}}
{{- $seconds -}}
{{- end -}}

{{- /* --reuse-values can omit keys introduced after the original install. */ -}}
{{- define "bonnyread.shutdownGrace" -}}
{{- if hasKey .Values "shutdownGrace" -}}
  {{- .Values.shutdownGrace -}}
{{- else -}}
  {{- "17s" -}}
{{- end -}}
{{- end -}}

{{- define "bonnyread.validateShutdown" -}}
{{- $termination := toString .Values.terminationGracePeriodSeconds -}}
{{- $preStop := toString .Values.preStopSleepSeconds -}}
{{- if not (and (regexMatch "^[0-9]+$" $termination) (regexMatch "^[0-9]+$" $preStop)) -}}
  {{- fail "terminationGracePeriodSeconds and preStopSleepSeconds must be non-negative whole seconds" -}}
{{- end -}}
{{- $drain := include "bonnyread.shutdownSeconds" (list "readinessDrain" (default "0s" .Values.readinessDrain)) | float64 -}}
{{- $grace := include "bonnyread.shutdownSeconds" (list "shutdownGrace" (include "bonnyread.shutdownGrace" .)) | float64 -}}
{{- /* cmd/bonnyread reserves three seconds for closing after the worker grace. */ -}}
{{- $minimum := addf (float64 $preStop) $drain $grace 3 | ceil -}}
{{- if lt (float64 $termination) $minimum -}}
  {{- fail (printf "terminationGracePeriodSeconds must be at least %.0f seconds to cover preStopSleepSeconds, readinessDrain, shutdownGrace and 3s for closing" $minimum) -}}
{{- end -}}
{{- range .Values.extraEnv -}}
  {{- if has .name (list "BONNYREAD_SHUTDOWN_GRACE" "BONNYREAD_READINESS_DRAIN" "SHUTDOWN_GRACE" "READINESS_DRAIN") -}}
    {{- fail "Set shutdownGrace and readinessDrain directly instead of overriding the shutdown environment in extraEnv" -}}
  {{- end -}}
{{- end -}}
{{- end -}}
