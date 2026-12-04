{{- define "factory.reviewerRunbookSelector" -}}
app.kubernetes.io/name: factory-reviewer-runbook
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}
{{- define "runbook.ownerContainer" -}}
- name: runbook-owner
  image: {{ include "factory.connectorImage" .root | quote }}
  args: ["runbook-kagent-revert"]
  resources:
    requests: {cpu: 10m, memory: 32Mi}
    limits: {memory: 128Mi}
  env:
    - {name: RUNBOOK_OWNER, value: {{ .owner }}}
    - {name: KAGENT_AUTHORITY, value: {{ .root.Values.kagent.config.server.auth.serviceAccount.authority | quote }}}
    # Self-healing of wedged sessions (HOME-1536): RevertSession only, capped.
    - {name: RUNBOOK_HEAL, value: {{ .root.Values.runbookRevert.heal | default false | quote }}}
  {{- if .root.Values.runbookRevert.heal }}
  ports:
    - {name: heal-metrics, containerPort: 9091, protocol: TCP}
  {{- end }}
  securityContext:
    allowPrivilegeEscalation: false
    readOnlyRootFilesystem: true
    capabilities: {drop: ["ALL"]}
  volumeMounts:
    - {name: kagent-token, mountPath: /var/run/secrets/kagent, readOnly: true}
    - {name: ate, mountPath: /var/run/ate, readOnly: true}
    - {name: runbook-api, mountPath: /var/run/secrets/kubernetes.io/serviceaccount, readOnly: true}
{{- end }}
{{- define "runbook.ownerVolumes" -}}
- name: ate
  projected:
    defaultMode: 0440
    sources:
      - clusterTrustBundle:
          signerName: servicedns.podcert.ate.dev/identity
          labelSelector:
            matchLabels:
              podcert.ate.dev/canarying: live
          path: ca.pem
      - podCertificate:
          signerName: postgres.podcert.ate.dev/identity
          keyType: ECDSAP384
          credentialBundlePath: client.pem
          userAnnotations:
            postgres.podcert.ate.dev/username: factory_reaper
- name: runbook-api
  projected:
    sources:
      - serviceAccountToken: {path: token, expirationSeconds: 3600}
      - configMap:
          name: kube-root-ca.crt
          items: [{key: ca.crt, path: ca.crt}]
{{- end }}
