affinity:
  podAntiAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      - topologyKey: kubernetes.io/hostname
        labelSelector:
          matchLabels:
            {{- include "session-mesh.selector" . | nindent 12 }}
volume:
  name: bench
  configMap: {name: observer}
mount: &mount
  name: bench
  mountPath: /bench
  readOnly: true
env:
  - name: NODE
    valueFrom:
      fieldRef: {fieldPath: spec.nodeName}
  - name: IMAGE
    value: {{ .Values.image.digest | quote }}
  - name: BENCH_SCRIPT
    value: /bench/metrics.exs
flags: >-
  -eval "apply('Elixir.Code',eval_file,[list_to_binary(os:getenv(atom_to_list('BENCH_SCRIPT')))])."
baseline:
  name: baseline
  image: "{{ .Values.wedges.ingress.envoySidecar.image.repository }}:{{ .Values.wedges.ingress.envoySidecar.image.tag }}"
  args: ["-c", "/bench/baseline.yaml", "--base-id", "1"]
  volumeMounts: [*mount]
  securityContext:
    {{- toYaml .Values.securityContext | nindent 4 }}
  resources:
    {{- toYaml .Values.wedges.ingress.envoySidecar.resources | nindent 4 }}
  readinessProbe:
    tcpSocket: {port: 8082}
