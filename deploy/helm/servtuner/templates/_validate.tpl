{{/*
All value validation lives here and is included once, from validate.yaml. Errors are
collected so one render reports every contradiction. TLS and plain settings never mix on a
connection and are never inferred.
*/}}
{{- define "servtuner.validate" -}}
{{- $errors := list -}}
{{- $values := .Values -}}
{{- $root := . -}}
{{- $tls := $values.tls -}}

{{- /* tls.enabled, tls.clientAuth, tls.source, tls.connections.*, postgres.auth */ -}}
{{- $tlsValid := true -}}
{{- if hasKey $tls "mode" -}}
  {{- $tlsValid = false -}}
  {{- $errors = append $errors (printf "tls.mode %q was replaced in servtuner 0.2: set tls.enabled (true or false) and tls.clientAuth (required, optional or none)" (toString $tls.mode)) -}}
{{- end -}}
{{- if not (kindIs "bool" $tls.enabled) -}}
  {{- $tlsValid = false -}}
  {{- $errors = append $errors (printf "tls.enabled must be true or false, not %q" (toString $tls.enabled)) -}}
{{- end -}}
{{- if not (has $tls.clientAuth (list "required" "optional" "none")) -}}
  {{- $tlsValid = false -}}
  {{- $errors = append $errors (printf "tls.clientAuth %q is unknown; use required, optional or none" (toString $tls.clientAuth)) -}}
{{- end -}}
{{- if not (has $tls.source (list "cert-manager" "secret")) -}}
  {{- $tlsValid = false -}}
  {{- $errors = append $errors (printf "tls.source %q is unknown; use cert-manager or secret" $tls.source) -}}
{{- end -}}
{{- if (((.Values.rbac).tuning).namespaces) -}}
  {{- $errors = append $errors "rbac.tuning.namespaces was replaced in servtuner 0.2 by managedServers.namespace: one namespace (default: the release namespace) for every managed server" -}}
{{- end -}}
{{- /* Sign-in is HTTPS only; a leftover true is what 0.2 always does, so only false is refused. */ -}}
{{- $cookie := ($values.auth).cookie -}}
{{- if and (kindIs "map" $cookie) (eq (lower (toString $cookie.secure)) "false") -}}
  {{- $errors = append $errors "auth.cookie.secure: false was removed in servtuner 0.2: sign-in is HTTPS only. Open servtuner over HTTPS (the Gateway's https listener) or at localhost, or set auth.mode: none to turn sign-in off" -}}
{{- end -}}
{{- if hasKey $tls "hops" -}}
  {{- $tlsValid = false -}}
  {{- $errors = append $errors "tls.hops was replaced in servtuner 0.2: set tls.connections.<name>: true|false (benchApi, benchPrometheus, ingressApi, objectStore, postgres); each component presents its one certificate with TLS, and postgres.auth (certificate or password) replaces tls.hops.postgres.clientCert" -}}
{{- end -}}
{{- $names := include "servtuner.connectionNames" $root | fromJsonArray -}}
{{- if not (kindIs "map" ($tls.connections | default dict)) -}}
  {{- $tlsValid = false -}}
  {{- $errors = append $errors "tls.connections must be a map of connection names to true or false" -}}
{{- else -}}
  {{- range $connection, $value := $tls.connections -}}
    {{- if not (has $connection $names) -}}
      {{- $tlsValid = false -}}
      {{- $errors = append $errors (printf "tls.connections.%s is unknown; the connections are %s" $connection (join ", " $names)) -}}
    {{- else if not (kindIs "bool" $value) -}}
      {{- $tlsValid = false -}}
      {{- $errors = append $errors (printf "tls.connections.%s must be true or false, not %q" $connection (toString $value)) -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- if not (has (toString $values.postgres.auth) (list "certificate" "password")) -}}
  {{- $tlsValid = false -}}
  {{- $errors = append $errors (printf "postgres.auth %q is unknown; use certificate or password" (toString $values.postgres.auth)) -}}
{{- end -}}

{{- if $tlsValid -}}
  {{- /* The api has one listener, so its two inbound connections must agree. */ -}}
  {{- if ne (include "servtuner.connectionTls" (dict "root" $root "connection" "benchApi")) (include "servtuner.connectionTls" (dict "root" $root "connection" "ingressApi")) -}}
    {{- $errors = append $errors "tls.connections.benchApi and tls.connections.ingressApi must agree: the api has a single listener" -}}
  {{- end -}}
  {{- /* A client certificate is sent only over TLS. */ -}}
  {{- if and (eq $values.postgres.auth "certificate") (not (include "servtuner.connectionTls" (dict "root" $root "connection" "postgres"))) -}}
    {{- $errors = append $errors "postgres.auth is certificate but the postgres connection does not use TLS: use password, or TLS on the postgres connection" -}}
  {{- end -}}
  {{- if and (eq $values.postgres.auth "password") (eq $values.postgres.mode "external") (not $values.postgres.external.passwordSecretRef.name) -}}
    {{- $errors = append $errors "postgres.auth is password, so postgres.external.passwordSecretRef.name is required" -}}
  {{- end -}}

  {{- /* Cert Secrets set for a role no connection uses (for example with TLS off). */ -}}
  {{- range $role, $secretName := $tls.secrets -}}
    {{- if and $secretName (not (include "servtuner.roleSecretNeeded" (dict "root" $root "role" $role))) -}}
      {{- $errors = append $errors (printf "tls.secrets.%s is set but no connection uses it (a connection without TLS must not carry certificate Secrets)" $role) -}}
    {{- end -}}
  {{- end -}}
  {{- if and $tls.caSecretRef (not (include "servtuner.anyTls" $root)) -}}
    {{- $errors = append $errors "tls.caSecretRef is set but no connection uses TLS (a connection without TLS must not carry certificate Secrets)" -}}
  {{- end -}}

  {{- /* Connections with TLS need certificates from the chosen source. */ -}}
  {{- if eq $tls.source "secret" -}}
    {{- range $role := list "api" "bench" "ingress" "postgres" "postgresReplication" -}}
      {{- if and (include "servtuner.roleSecretNeeded" (dict "root" $root "role" $role)) (not (get $tls.secrets $role)) -}}
        {{- $errors = append $errors (printf "tls.source is secret and a connection with TLS needs tls.secrets.%s, which is empty" $role) -}}
      {{- end -}}
    {{- end -}}
  {{- else if include "servtuner.anyTls" $root -}}
    {{- if not $tls.certManager.issuerRef.name -}}
      {{- $errors = append $errors "tls.source is cert-manager and a connection uses TLS, so tls.certManager.issuerRef.name is required" -}}
    {{- end -}}
  {{- end -}}
{{- end -}}

{{- /* Storage */ -}}
{{- if not (has $values.storage.backend (list "file" "s3")) -}}
  {{- $errors = append $errors (printf "storage.backend %q is unknown; use file or s3" $values.storage.backend) -}}
{{- else if eq $values.storage.backend "file" -}}
  {{- $pvc := $values.storage.file.pvc -}}
  {{- if and (not $pvc.create) (not $pvc.existingClaim) -}}
    {{- $errors = append $errors "storage.backend is file but there is no PVC: set storage.file.pvc.create=true or storage.file.pvc.existingClaim (an emptyDir would lose every run)" -}}
  {{- end -}}
  {{- if and $pvc.create $pvc.existingClaim -}}
    {{- $errors = append $errors "storage.file.pvc.create and storage.file.pvc.existingClaim are both set; choose one" -}}
  {{- end -}}
  {{- if not (has $pvc.accessMode (list "ReadWriteMany" "ReadWriteOnce")) -}}
    {{- $errors = append $errors (printf "storage.file.pvc.accessMode %q is unknown; use ReadWriteMany or ReadWriteOnce" $pvc.accessMode) -}}
  {{- end -}}
  {{- if include "servtuner.hasSeparateRunsNamespace" $root -}}
    {{- if $pvc.create -}}
      {{- $errors = append $errors (printf "storage.file.pvc.create renders one claim in the release namespace, but bench Jobs run in %q: leave namespaces.runs empty, or use storage.file.pvc.existingClaim" (include "servtuner.runsNamespace" $root)) -}}
    {{- else if ne $pvc.accessMode "ReadWriteMany" -}}
      {{- $errors = append $errors "a separate runs namespace with the file backend needs storage.file.pvc.accessMode=ReadWriteMany: a ReadWriteOnce volume cannot be shared across namespaces" -}}
    {{- end -}}
  {{- end -}}
{{- else -}}
  {{- $s3 := $values.storage.s3 -}}
  {{- if not $s3.bucket -}}{{- $errors = append $errors "storage.backend is s3 but storage.s3.bucket is empty" -}}{{- end -}}
  {{- if not (has $s3.credentials.source (list "secret" "ambient")) -}}
    {{- $errors = append $errors (printf "storage.s3.credentials.source %q is unknown; use secret or ambient" $s3.credentials.source) -}}
  {{- else if and (eq $s3.credentials.source "secret") (not $s3.credentials.secretRef.name) -}}
    {{- $errors = append $errors "storage.s3.credentials.source is secret but secretRef.name is empty" -}}
  {{- end -}}
{{- end -}}

{{- /* Runner */ -}}
{{- if not (has $values.runner (list "kubernetes" "subprocess")) -}}
  {{- $errors = append $errors (printf "runner %q is unknown; use kubernetes or subprocess" $values.runner) -}}
{{- end -}}
{{- if not (has $values.bench.targetAntiAffinity (list "required" "preferred")) -}}
  {{- $errors = append $errors (printf "bench.targetAntiAffinity %q is unknown; use required or preferred" $values.bench.targetAntiAffinity) -}}
{{- end -}}

{{- /* Ingress */ -}}
{{- if $values.ingress.enabled -}}
  {{- $ingressTls := $values.ingress.tls -}}
  {{- if and $ingressTls (not (kindIs "map" $ingressTls)) -}}
    {{- $errors = append $errors "ingress.tls must be a map: {secretName: <the Secret>, issue: true|false}, not a list of hosts" -}}
    {{- $ingressTls = dict -}}
  {{- end -}}
  {{- if and (hasKey (default dict $ingressTls) "issue") (not (kindIs "bool" $ingressTls.issue)) -}}
    {{- $errors = append $errors (printf "ingress.tls.issue must be true or false, not %q" (toString $ingressTls.issue)) -}}
  {{- end -}}
  {{- with (default dict $ingressTls).secretName -}}
    {{- $taken := . -}}
    {{- range $role := list "api" "bench" "ingress" "postgres" "postgresReplication" -}}
      {{- if eq $taken (include "servtuner.tlsSecretName" (dict "root" $root "role" $role)) -}}
        {{- $errors = append $errors (printf "ingress.tls.secretName %q is the chart's %s certificate Secret: name another Secret for the browser's certificate" $taken $role) -}}
      {{- end -}}
    {{- end -}}
  {{- end -}}
  {{- if and ((default dict $ingressTls).secretName) (eq (toString (default dict $ingressTls).issue) "true") -}}
    {{- if not (($values.tls.certManager).issuerRef).name -}}
      {{- $errors = append $errors "ingress.tls.secretName needs tls.certManager.issuerRef to issue it: name the issuer, or create the Secret yourself and set ingress.tls.issue: false" -}}
    {{- end -}}
    {{- if not ($root.Capabilities.APIVersions.Has "cert-manager.io/v1") -}}
      {{- $errors = append $errors "ingress.tls.secretName needs cert-manager (cert-manager.io/v1) to issue the Ingress's certificate; or create the Secret yourself and set ingress.tls.issue: false" -}}
    {{- end -}}
  {{- end -}}
  {{- if not $values.ingress.host -}}
    {{- $errors = append $errors "ingress.enabled is true but ingress.host is empty" -}}
  {{- end -}}
{{- end -}}

{{- if $values.ingress.enabled -}}
  {{- /* The chart owns the backend TLS annotations: a user value must never weaken them. */ -}}
  {{- range $key, $_ := $values.ingress.annotations -}}
    {{- if or (hasSuffix "/backend-protocol" $key) (contains "/proxy-ssl-" $key) -}}
      {{- $errors = append $errors (printf "ingress.annotations.%s is set by the chart from tls.connections.ingressApi; remove it" $key) -}}
    {{- end -}}
  {{- end -}}
{{- end -}}

{{- /* The api's path, which the Ingress and the gateway's routes share. */ -}}
{{- if and $values.ingress.apiPath (or $values.ingress.enabled $values.gateway.enabled) -}}
  {{- if not (regexMatch "^(/[A-Za-z0-9._~-]+)+$" $values.ingress.apiPath) -}}
    {{- $errors = append $errors (printf "ingress.apiPath %q must be a path such as /api (never /)" $values.ingress.apiPath) -}}
  {{- end -}}
  {{- /* An api path equal to, or a prefix of, the UI path would shadow the UI. */ -}}
  {{- $uiPath := include "servtuner.uiPath" $root -}}
  {{- $apiPath := include "servtuner.apiPath" $root -}}
  {{- if or (eq $uiPath $apiPath) (hasPrefix (printf "%s/" $apiPath) $uiPath) -}}
    {{- $errors = append $errors (printf "ingress.apiPath %q is equal to or a prefix of the UI path %q (frontend.basePath), which would shadow the UI" $apiPath $uiPath) -}}
  {{- end -}}
{{- end -}}

{{- /* Postgres */ -}}
{{- if not (has $values.postgres.mode (list "cnpg" "external")) -}}
  {{- $errors = append $errors (printf "postgres.mode %q is unknown; use cnpg or external" $values.postgres.mode) -}}
{{- else if eq $values.postgres.mode "cnpg" -}}
  {{- if not (.Capabilities.APIVersions.Has "postgresql.cnpg.io/v1") -}}
    {{- $errors = append $errors "postgres.mode is cnpg but postgresql.cnpg.io/v1 is not available: install the CloudNativePG operator, or set postgres.mode=external" -}}
  {{- end -}}
  {{- /* The operator's default image names a public registry the site cannot reach. */ -}}
  {{- if and $values.global.imageRegistry (not $values.postgres.cnpg.imageName) -}}
    {{- $errors = append $errors "global.imageRegistry is set but postgres.cnpg.imageName is empty: name the Postgres image, or the operator pulls its default from a public registry" -}}
  {{- end -}}
{{- else if not $values.postgres.external.host -}}
  {{- $errors = append $errors "postgres.mode is external but postgres.external.host is empty" -}}
{{- end -}}

{{- /* subprocess.secrets: mounted into the api pod, so meaningless under another runner. */ -}}
{{- if and $values.subprocess.secrets (ne $values.runner "subprocess") -}}
  {{- $errors = append $errors "subprocess.secrets is set but runner is not subprocess: the Kubernetes runner mounts a run's Secrets into its Job itself" -}}
{{- end -}}
{{- range $values.subprocess.secrets -}}
  {{- if not (regexMatch "^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$" (toString .)) -}}
    {{- $errors = append $errors (printf "subprocess.secrets: %q is not a Secret name" (toString .)) -}}
  {{- end -}}
{{- end -}}

{{- if not (has $values.secretStore (list "kubernetes" "none")) -}}
  {{- $errors = append $errors (printf "secretStore %q is unknown; use kubernetes or none" $values.secretStore) -}}
{{- end -}}

{{- /* gateway */ -}}
{{- $gateway := $values.gateway -}}
{{- if $gateway.enabled -}}
  {{- if $values.ingress.enabled -}}
    {{- $errors = append $errors "gateway.enabled and ingress.enabled are both set: route through one of them" -}}
  {{- end -}}
  {{- if not $gateway.parentRefs -}}
    {{- $errors = append $errors "gateway.parentRefs is empty: name the Gateway the routes attach to" -}}
  {{- end -}}
  {{- if not $gateway.hostname -}}
    {{- $errors = append $errors "gateway.hostname is required when gateway.enabled" -}}
  {{- end -}}
  {{- if not ($root.Capabilities.APIVersions.Has "gateway.networking.k8s.io/v1") -}}
    {{- $errors = append $errors "gateway.enabled but gateway.networking.k8s.io/v1 is not available: install a Gateway API implementation (Envoy Gateway)" -}}
  {{- end -}}
  {{- if and (include "servtuner.connectionTls" (dict "root" $root "connection" "ingressApi")) (not ($root.Capabilities.APIVersions.Has "gateway.envoyproxy.io/v1alpha1")) -}}
    {{- $errors = append $errors "gateway.enabled with TLS to the api needs Envoy Gateway's gateway.envoyproxy.io/v1alpha1 (its Backend carries the TLS settings and the gateway's client certificate)" -}}
  {{- end -}}
  {{- if $gateway.certificate.secretName -}}
    {{- if not (($values.tls.certManager).issuerRef).name -}}
      {{- $errors = append $errors "gateway.certificate.secretName needs tls.certManager.issuerRef to issue it: name the issuer, or leave the Secret to the site and secretName empty" -}}
    {{- end -}}
    {{- if not ($root.Capabilities.APIVersions.Has "cert-manager.io/v1") -}}
      {{- $errors = append $errors "gateway.certificate.secretName needs cert-manager (cert-manager.io/v1) to issue the Gateway's certificate" -}}
    {{- end -}}
  {{- end -}}
  {{- with $gateway.envoy.extAuth -}}
  {{- if and .enabled (or (not .service.name) (not .service.port)) -}}
    {{- $errors = append $errors "gateway.envoy.extAuth.enabled needs service.name and service.port" -}}
  {{- end -}}
  {{- end -}}
{{- end -}}

{{- /* auth */ -}}
{{- $auth := $values.auth -}}
{{- if not (has $auth.mode (list "local" "none")) -}}
  {{- $errors = append $errors (printf "auth.mode %q is unknown; use local or none" $auth.mode) -}}
{{- end -}}
{{- if and (eq $auth.mode "local") (not $auth.methods) -}}
  {{- $errors = append $errors "auth.methods is empty: auth.mode local needs local, forward_header or both" -}}
{{- end -}}
{{- range $auth.methods -}}
  {{- if not (has . (list "local" "forward_header")) -}}
    {{- $errors = append $errors (printf "auth.methods: %q is unknown; use local or forward_header" .) -}}
  {{- end -}}
{{- end -}}
{{- if not (has $auth.forwardHeader.provisioning (list "refuse" "viewer")) -}}
  {{- $errors = append $errors (printf "auth.forwardHeader.provisioning %q is unknown; use refuse or viewer" $auth.forwardHeader.provisioning) -}}
{{- end -}}
{{- if not $auth.forwardHeader.userHeader -}}
  {{- $errors = append $errors "auth.forwardHeader.userHeader is empty" -}}
{{- end -}}
{{- if gt (int $auth.session.idleTimeoutSeconds) (int $auth.session.absoluteLifetimeSeconds) -}}
  {{- $errors = append $errors "auth.session.idleTimeoutSeconds may not exceed auth.session.absoluteLifetimeSeconds" -}}
{{- end -}}

{{- /* prometheus.url: its scheme says whether the connection is TLS, and it must agree with the
     connection's setting, as bench checks every RunSpec it gets (tlsconfig.CheckScheme). */ -}}
{{- $prometheusURL := toString (($values.prometheus).url | default "") -}}
{{- $prometheusScheme := lower $prometheusURL -}}{{- /* schemes are case-insensitive, as in bench */ -}}
{{- if and $tlsValid $prometheusURL -}}
  {{- $prometheusTls := include "servtuner.connectionTls" (dict "root" $root "connection" "benchPrometheus") -}}
  {{- if and $prometheusTls (not (hasPrefix "https://" $prometheusScheme)) -}}
    {{- $errors = append $errors (printf "prometheus.url %q is not https:// but the bench → Prometheus connection uses TLS: use https://, or set tls.connections.benchPrometheus: false for a Prometheus that serves plain HTTP" $prometheusURL) -}}
  {{- else if and (not $prometheusTls) (not (hasPrefix "http://" $prometheusScheme)) -}}
    {{- $errors = append $errors (printf "prometheus.url %q is not http:// but the bench → Prometheus connection has no TLS: use http://, or turn TLS on for tls.connections.benchPrometheus" $prometheusURL) -}}
  {{- end -}}
{{- end -}}

{{- /* storage.s3.endpoint: the same rule the api applies at start (settings/reader.py _read_s3), so values it
     would refuse fail here instead of as a crash-looping api. Case-sensitive, as the api checks. */ -}}
{{- if and $tlsValid (eq (toString $values.storage.backend) "s3") -}}
  {{- $s3Endpoint := toString (($values.storage.s3).endpoint | default "") -}}
  {{- if include "servtuner.connectionTls" (dict "root" $root "connection" "objectStore") -}}
    {{- if and $s3Endpoint (not (hasPrefix "https://" $s3Endpoint)) -}}
      {{- $errors = append $errors (printf "storage.s3.endpoint %q is not https:// but the object-store connection uses TLS: use https://, or set tls.connections.objectStore: false for a store that serves plain HTTP" $s3Endpoint) -}}
    {{- end -}}
  {{- else if not (hasPrefix "http://" $s3Endpoint) -}}
    {{- $errors = append $errors (printf "storage.s3.endpoint %q is not http:// but the object-store connection has no TLS: name the store's http:// endpoint, or set tls.connections.objectStore: true (AWS S3 is https only; that needs tls.certManager.issuerRef or tls.secrets for servtuner's certificates)" $s3Endpoint) -}}
  {{- end -}}
{{- end -}}

{{- if $errors -}}
{{- fail (printf "invalid servtuner values:\n  - %s" (join "\n  - " $errors)) -}}
{{- end -}}
{{- end -}}
