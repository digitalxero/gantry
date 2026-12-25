{{- define "gantry.labels" -}}
app.kubernetes.io/name: gantry
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/component: {{ .Values.mode | quote }}
{{- if eq .Values.mode "controller" }}
gantry.dev/cluster: {{ required "set config.cluster for a controller" .Values.config.cluster | quote }}
{{- end }}
{{- end }}

{{- define "gantry.security" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop: ["ALL"]
{{- end }}

{{- define "gantry.published" -}}
{{- if and .Values.releaseUpdates (not .Values.candidates) (hasPrefix "registry.gitlab.com/digitalxero/gantry@sha256:" .Values.image) -}}true{{- end -}}
{{- end }}

{{- define "gantry.config" -}}
{{- $cfg := deepCopy .Values.config -}}
{{- if or (hasKey $cfg "controllerTLS") (hasKey $cfg "controllerListen") -}}
{{- fail "the chart supplies controllerTLS and controllerListen from controllerPKI and the trust domain" -}}
{{- end -}}
{{- $domain := required "set controllerTrustDomain" .Values.controllerTrustDomain -}}
{{- if or (gt (len $domain) 253) (not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$" $domain)) -}}
{{- fail "controllerTrustDomain must be a DNS name" -}}
{{- end -}}
{{- $pki := .Values.controllerPKI -}}
{{- $tls := dict "trustDomain" $domain -}}
{{- if eq $pki.mode "managed" -}}
{{- $_ := set $tls "mode" "managed" -}}
{{- if eq .Values.mode "hub" -}}
{{- $_ := set $tls "serverName" (required "set controllerPKI.serverName to the controller endpoint DNS name or IP" $pki.serverName) -}}
{{- $_ := set $tls "lifetime" (required "set controllerPKI.lifetime" $pki.lifetime) -}}
{{- else -}}
{{- $_ := set $tls "secretNamespace" .Release.Namespace -}}
{{- $_ := set $tls "secretName" (required "set controllerTLSSecret to the pre-enrolled identity Secret" .Values.controllerTLSSecret) -}}
{{- end -}}
{{- else -}}
{{- $_ := set $tls "mode" "external" -}}
{{- $_ := set $tls "caFile" "/etc/gantry-controller-tls/ca.crt" -}}
{{- $_ := set $tls "certFile" "/etc/gantry-controller-tls/tls.crt" -}}
{{- $_ := set $tls "keyFile" "/etc/gantry-controller-tls/tls.key" -}}
{{- end -}}
{{- $_ := set $cfg "controllerTLS" $tls -}}
{{- $_ := set $cfg "apiVersion" "gantry.dev/v1alpha1" -}}
{{- if eq .Values.mode "hub" -}}
{{- $_ := set $cfg "kind" "Hub" -}}
{{- if hasKey $cfg "updates" }}{{ fail "use releaseUpdates to configure hub upgrades" }}{{ end -}}
{{- if include "gantry.published" . -}}
{{- $_ := set $cfg "updates" (dict "mode" "kubernetes" "namespace" .Release.Namespace "statefulSet" .Release.Name) -}}
{{- else if not .Values.releaseUpdates -}}
{{- $_ := set $cfg "updates" (dict "mode" "disabled") -}}
{{- end -}}
{{- $_ := set $cfg "listen" ":8080" -}}
{{- $_ := set $cfg "controllerListen" ":8443" -}}
{{- $peers := list -}}
{{- range $i := until (int .Values.replicas) -}}
{{- $peers = append $peers (printf "http://%s-%d.%s-peers.%s.svc:8080" $.Release.Name $i $.Release.Name $.Release.Namespace) -}}
{{- end -}}
{{- $_ := set $cfg "wakePeers" $peers -}}
{{- $_ := set $cfg "wakeSecretEnv" "GANTRY_WAKE_SECRET" -}}
{{- else -}}
{{- $_ := set $cfg "kind" "Controller" -}}
{{- $_ := set $cfg "listen" ":8081" -}}
{{- if or (hasKey $cfg "kubeconfig") (hasKey $cfg "upgrade") -}}
{{- fail "the chart supplies in-cluster access and generates upgrade settings from candidates" -}}
{{- end -}}
{{- if include "gantry.published" . -}}
{{- $_ := set $cfg "upgrade" (dict "previewOnly" .Values.previewOnly "namespace" .Release.Namespace "deployment" .Release.Name "container" "controller" "gitlab" true) -}}
{{- else if .Values.candidates -}}
{{- $catalog := dict -}}
{{- range $version, $release := .Values.candidates -}}
{{- if not (regexMatch "^[0-9]+[.][0-9]+[.][0-9]+(-[a-zA-Z0-9.-]+)?$" $version) -}}
{{- fail "invalid candidate version" -}}
{{- end -}}
{{- if not (and (regexMatch "^[a-z0-9][a-z0-9.:/_-]*@sha256:[0-9a-f]{64}$" $release.image) (regexMatch "^[0-9a-f]{64}$" $release.sha256)) -}}
{{- fail "candidates require an immutable image reference and a binary SHA-256" -}}
{{- end -}}
{{- $_ := set $catalog $version (dict "binary" (printf "/candidates/%s" $version) "image" $release.image "sha256" $release.sha256) -}}
{{- end -}}
{{- $_ := set $cfg "upgrade" (dict "previewOnly" .Values.previewOnly "namespace" .Release.Namespace "deployment" .Release.Name "container" "controller" "candidates" $catalog) -}}
{{- end -}}
{{- end -}}
{{- toYaml $cfg -}}
{{- end -}}
