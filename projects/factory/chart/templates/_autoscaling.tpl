{{- /*
Worker pool autoscaling (ARCHITECTURE.md, "Worker pool autoscaling"). Off by
default: a pool's replicas stay agents.<name>.concurrency and no object here
renders. With agents.<name>.autoscaling.enabled, each binding's WorkerPool
gets a HorizontalPodAutoscaler that scales it between minReplicas (0) and
maxReplicas on factory_worker_pool_workers_wanted, which Prometheus Adapter
serves (projects/home-cluster/platform/prometheus-adapter).
*/ -}}

{{/* The autoscaling settings of an agent profile, defaults filled in, as JSON. */}}
{{- define "factory.workerAutoscaling" -}}
{{- $a := .agent -}}
{{- $as := $a.autoscaling | default dict -}}
{{- if and (eq (toString $as.enabled) "true") .root.Values.paused -}}
{{- dict "enabled" true "spare" 0 "minReplicas" 0 "maxReplicas" 1 "stabilizationSeconds" 0 "periodSeconds" 15 "scaleDownPods" 64 | toJson -}}
{{- else -}}
{{- $spare := 2 -}}
{{- if hasKey $as "spare" }}{{ $spare = int $as.spare }}{{ end -}}
{{- $min := 0 -}}
{{- if hasKey $as "minReplicas" }}{{ $min = int $as.minReplicas }}{{ end -}}
{{- /* The reviewer is not a connector binding: it sends to kagent itself, so the connector publishes no pending demand for its pool and the reaper publishes pending 0 in its place (FACTORY_REAPER_UNBOUND_POOLS). The pool then grows only from the actors it hosts, which two floors cover. */ -}}
{{- if and (eq (toString $as.enabled) "true") (eq (.key | default "") "reviewer") -}}
{{- $burst := int .root.Values.reviewer.concurrency -}}
{{- if lt $min $burst -}}
{{- fail (printf "autoscaling: the reviewer pool needs minReplicas of at least reviewer.concurrency (%d), got %d: its sends reach kagent without the connector, so a burst of reviews cannot wait for a scale-up" $burst $min) -}}
{{- end -}}
{{- if lt $spare 1 -}}
{{- fail "autoscaling: the reviewer pool needs a spare of at least 1: it grows from the actors it hosts, and a goal check session needs a worker beside the review session's" -}}
{{- end -}}
{{- end -}}
{{- $max := add (int $a.concurrency) $spare -}}
{{- if $as.maxReplicas }}{{ $max = int $as.maxReplicas }}{{ end -}}
{{- if and (eq (toString $as.enabled) "true") (eq (.key | default "") "reviewer") (le $max $min) -}}
{{- fail (printf "autoscaling: the reviewer pool needs maxReplicas above minReplicas (%d), got %d: with no room to grow, the spare for goal check sessions never starts" $min $max) -}}
{{- end -}}
{{- $down := $as.scaleDown | default dict -}}
{{- $stabilization := 1800 -}}
{{- if hasKey $down "stabilizationSeconds" }}{{ $stabilization = int $down.stabilizationSeconds }}{{ end -}}
{{- $period := 300 -}}
{{- if hasKey $down "periodSeconds" }}{{ $period = int $down.periodSeconds }}{{ end -}}
{{- if gt $min $max -}}
{{- fail (printf "autoscaling: minReplicas %d is above maxReplicas %d" $min $max) -}}
{{- end -}}
{{- dict "enabled" (ternary true false (eq (toString $as.enabled) "true")) "spare" $spare "minReplicas" $min "maxReplicas" $max "stabilizationSeconds" $stabilization "periodSeconds" $period | toJson -}}
{{- end -}}
{{- end -}}

{{/*
The HorizontalPodAutoscaler of one WorkerPool, or nothing. It emits a leading
"---" document separator, so the caller includes it between documents and an
off pool renders byte for byte as before.
*/}}
{{- define "factory.workerPoolAutoscaler" -}}
{{- $s := include "factory.workerAutoscaling" (dict "agent" .agent "key" .key "root" .root) | fromJson -}}
{{- /* A non-control arm stores its sends under the Agent homelab-codex-<arm>, so the capacity row, the pending series and the send wait name a pool the HPA does not scale. At zero, such a send has no wake signal and no hold. */ -}}
{{- if and $s.enabled (eq (int $s.minReplicas) 0) .binding (not .root.Values.paused) -}}
{{- $binding := .binding -}}
{{- $pool := .pool -}}
{{- range $arm := (index (.root.Values.connector.bindings | default dict) .binding | default dict).arms -}}
{{- if ne $arm.name "control" -}}
{{- fail (printf "autoscaling: binding %s has the arm %q, so its pool cannot scale to zero: a non-control arm sends to the Agent %s-%s, a pool no HPA scales and no capacity row covers; set minReplicas to 1 or more" $binding $arm.name $pool $arm.name) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if $s.enabled -}}
{{- if .root.Values.workers.drainBeforeScaleDown -}}
{{ "\n" }}---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: {{ printf "limit-drain-write.%s.%s" .namespace .pool }}
  annotations: {argocd.argoproj.io/sync-wave: "-2"}
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
      - {apiGroups: [""], apiVersions: ["v1"], operations: ["UPDATE"], resources: ["pods"]}
  matchConditions:
    - name: controller
      expression: request.userInfo.username == 'system:serviceaccount:ate-system:ate-controller'
    - name: worker-namespace
      expression: request.namespace == '{{ .namespace }}'
  variables:
    - name: marker
      expression: "'factory.jomcgi.dev/drained-worker-uid'"
    - name: before
      expression: 'oldObject.metadata.?annotations.orValue({})'
    - name: after
      expression: 'object.metadata.?annotations.orValue({})'
  validations:
    - expression: >-
        oldObject.metadata.labels['ate.dev/worker-pool'] in
        {{- $names := list }}
        {{- range $p := include "factory.autoscaledPools" .root | fromJsonArray }}
        {{- if eq $p.namespace $.namespace }}{{ $names = append $names $p.name }}{{ end }}
        {{- end }}
        {{ $names | toJson }} &&
        variables.after[variables.marker] == oldObject.metadata.uid &&
        variables.before.all(k, k == variables.marker || (k in variables.after && variables.before[k] == variables.after[k])) &&
        variables.after.all(k, k == variables.marker || k in variables.before) &&
        object.spec == oldObject.spec && object.status == oldObject.status &&
        object.metadata.all(k, k in ['annotations','managedFields'] || (k in oldObject.metadata && object.metadata[k] == oldObject.metadata[k])) &&
        oldObject.metadata.all(k, k in ['annotations','managedFields'] || k in object.metadata) &&
        oldObject.metadata.?managedFields.orValue([]).all(e, e in object.metadata.?managedFields.orValue([])) &&
        object.metadata.?managedFields.orValue([]).all(e, e in oldObject.metadata.?managedFields.orValue([]) ||
          (e.manager == 'factory-worker-retirement' && e.operation == 'Update' &&
           e.apiVersion == 'v1' && e.?subresource.orValue('') == '' && e.fieldsType == 'FieldsV1' &&
           e.fieldsV1 in [{'f:metadata': {'f:annotations': {'f:factory.jomcgi.dev/drained-worker-uid': {}}}},
                          {'f:metadata': {'f:annotations': {'.': {}, 'f:factory.jomcgi.dev/drained-worker-uid': {}}}}]))
      message: The controller may only attest the UID of a worker in an activated pool.
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: {{ printf "limit-drain-write.%s.%s" .namespace .pool }}
  annotations: {argocd.argoproj.io/sync-wave: "-2"}
spec:
  policyName: {{ printf "limit-drain-write.%s.%s" .namespace .pool }}
  validationActions: [Deny]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: attest-drained-{{ .pool }}, namespace: {{ .namespace }}}
rules:
  - {apiGroups: [""], resources: [pods], verbs: [patch]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: attest-drained-{{ .pool }}, namespace: {{ .namespace }}}
subjects:
  - {kind: ServiceAccount, name: ate-controller, namespace: ate-system}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: attest-drained-{{ .pool }}}
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: {{ printf "worker-drain-marker.%s.%s" .namespace .pool }}
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
      - {apiGroups: [""], apiVersions: ["v1"], operations: ["CREATE", "UPDATE"], resources: ["pods"]}
    objectSelector:
      matchLabels: {ate.dev/worker-pool: {{ .pool | quote }}}
  matchConditions:
    - name: pool-namespace
      expression: request.namespace == '{{ .namespace }}'
  validations:
    - expression: >-
        !has(object.metadata.annotations) ||
        !('factory.jomcgi.dev/drained-worker-uid' in object.metadata.annotations) ||
        (request.operation == 'UPDATE' && request.userInfo.username == 'system:serviceaccount:ate-system:ate-controller') ||
        (oldObject != null && has(oldObject.metadata.annotations) &&
        'factory.jomcgi.dev/drained-worker-uid' in oldObject.metadata.annotations &&
        oldObject.metadata.annotations['factory.jomcgi.dev/drained-worker-uid'] == object.metadata.annotations['factory.jomcgi.dev/drained-worker-uid'] &&
        has(oldObject.metadata.labels) && 'ate.dev/worker-pool' in oldObject.metadata.labels &&
        oldObject.metadata.labels['ate.dev/worker-pool'] == '{{ .pool }}')
      message: Only ate-controller can certify that a worker has drained.
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: {{ printf "worker-drain-marker.%s.%s" .namespace .pool }}
spec:
  policyName: {{ printf "worker-drain-marker.%s.%s" .namespace .pool }}
  validationActions: [Deny]
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: {{ printf "protect-workers.%s.%s" .namespace .pool }}
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
      - apiGroups: [""]
        apiVersions: ["v1"]
        operations: ["DELETE"]
        resources: ["pods"]
    objectSelector:
      matchLabels:
        ate.dev/worker-pool: {{ .pool | quote }}
  matchConditions:
    - name: pool-namespace
      expression: request.namespace == '{{ .namespace }}'
    - name: replica-reduction
      expression: request.userInfo.username in ['system:serviceaccount:kube-system:replicaset-controller', 'system:kube-controller-manager']
  validations:
    - expression: >-
        has(oldObject.metadata.annotations) &&
        'factory.jomcgi.dev/drained-worker-uid' in oldObject.metadata.annotations &&
        oldObject.metadata.annotations['factory.jomcgi.dev/drained-worker-uid'] == oldObject.metadata.uid &&
        'controller.kubernetes.io/pod-deletion-cost' in oldObject.metadata.annotations &&
        oldObject.metadata.annotations['controller.kubernetes.io/pod-deletion-cost'] == '0'
      message: Scale-down requires a drained worker with zero deletion cost.
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: {{ printf "protect-workers.%s.%s" .namespace .pool }}
spec:
  policyName: {{ printf "protect-workers.%s.%s" .namespace .pool }}
  validationActions: [Deny]
{{- end }}
{{ "\n" }}---
# Scales the WorkerPool of the same name on the workers it needs. The HPA owns
# spec.replicas of the pool, and the pool's spec.replicas in this chart is only
# its first value. Argo CD must ignore that field for this pool
# (factory/deploy/application.yaml ignoreDifferences), and a pool at zero was
# put there by this HPA, which records ScaledToZero.
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: {{ .pool }}
  namespace: {{ .namespace }}
  labels:
    {{- include "factory.labels" .root | nindent 4 }}
  annotations:
    {{- if .retain }}
    argocd.argoproj.io/sync-options: Prune=false
    {{- end }}
    argocd.argoproj.io/sync-wave: "3"
spec:
  scaleTargetRef:
    apiVersion: ate.dev/v1
    kind: WorkerPool
    name: {{ .pool }}
  minReplicas: {{ $s.minReplicas }}
  maxReplicas: {{ $s.maxReplicas }}
  metrics:
    - type: External
      external:
        metric:
          name: factory_worker_pool_workers_wanted
          selector:
            matchLabels:
              pool_namespace: {{ .namespace | quote }}
              pool: {{ .pool | quote }}
        target:
          type: AverageValue
          averageValue: "1"
  behavior:
    # tolerance 0: the HPA's default 10% would ignore a gap below 10% of the
    # current replicas, which with AverageValue 1 hides one worker above about
    # 10 replicas. Needs the HPAConfigurableTolerance feature gate; the API
    # drops the field when it is off.
    # A run that arrives at zero wakes the whole pool at once.
    scaleUp:
      tolerance: "0"
      stabilizationWindowSeconds: 0
      policies:
        - type: Pods
          value: {{ $s.maxReplicas }}
          periodSeconds: 15
    # Slow and one pod at a time: the pool follows the highest demand of the
    # last stabilizationSeconds, and the reaper marks the workers that host an
    # actor so the ReplicaSet removes idle ones first.
    scaleDown:
      tolerance: "0"
      stabilizationWindowSeconds: {{ $s.stabilizationSeconds }}
      policies:
        - type: Pods
          value: {{ $s.scaleDownPods | default 1 }}
          periodSeconds: {{ $s.periodSeconds }}
{{- end -}}
{{- end -}}

{{/*
The pools whose autoscaling is on, as JSON: [{namespace, name, spare,
unbound}]. The reaper publishes demand and capacity for exactly these.
unbound marks a pool no connector binding sends to (the reviewer's): the
reaper also publishes its pending demand, at 0.
*/}}
{{- define "factory.autoscaledPools" -}}
{{- $ := . -}}
{{- $out := list -}}
{{- range $r := .Values.repositories -}}
{{- $coder := include "factory.workerAutoscaling" (dict "agent" (index $.Values.agents $r.agent) "key" $r.agent "root" $) | fromJson -}}
{{- if $coder.enabled -}}
{{- $out = append $out (dict "namespace" $r.namespace "name" (include "factory.bindingAgentName" $r) "spare" $coder.spare "unbound" (ternary true false (not (empty $.Values.paused)))) -}}
{{- range $pool := $r.drainPools -}}
{{- $out = append $out (dict "namespace" $r.namespace "name" $pool "spare" $coder.spare "unbound" true) -}}
{{- end -}}
{{- end -}}
{{- if $.Values.reviewer.enabled -}}
{{- $review := include "factory.workerAutoscaling" (dict "agent" (index $.Values.agents "reviewer") "key" "reviewer" "root" $) | fromJson -}}
{{- if $review.enabled -}}
{{- $out = append $out (dict "namespace" (include "factory.reviewerNamespace" (dict "root" $ "binding" $r)) "name" (include "factory.bindingAgentName" (dict "name" $r.name "agent" "reviewer")) "spare" $review.spare "unbound" true) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}
