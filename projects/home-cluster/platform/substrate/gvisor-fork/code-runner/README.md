Build the runner's Bazel targets `:image`, `:template` and `:conformance_job`.
CI publishes the amd64 apko image through `//bazel/images:push_all`. The template
and conformance Job use that image digest. PR CI runs `:runner_test` and
`:template_build_test`.

After publication, run the rendered code-runner-conformance.yaml on the dev
cluster with the existing fork conformance identity and network policies.
Provision a dedicated gateway-capable dev WorkerPool named
`code-runner-conformance` with label `workload: code-runner-conformance` and
image pull access. Use a fresh worker process or one already pinned to the
conformance atespace. Reserve 2816 MiB for the 768 MiB seed and four 512 MiB
children, plus capacity for worker and sandbox overhead. Check
the C1–C8 results before provisioning the pool. The harness removes its test
atespaces. Remove the generated Job and ConfigMap after collecting its log.

For serving, create the code-runner atespace, set the rendered template's
metadata.atespace and workerSelector.matchLabels.workload to code-runner,
and install it there. Provide a separate pool labeled `workload: code-runner`
with eligible workers and capacity for the seed, waiting and in-flight children. Start the runner-specific Engine gate built by
`gate/image:image` with the arguments in pool.args, its own pod name,
scoped actor API identity and router certificate. Mount the fork CLI image at /cli, the integration's policy at
/policy/policy.yaml and the trust inputs used by the X5 Job. Use one gate
per policy. The gate attaches the policy before each resume and discards
children when attachment fails. The pool takes a
waiting child once and disables replay by setting the retry threshold above
the maximum deadline. Removing the gate and atespace retires the children
and seed. The published image remains in the registry.

POST JSON to the gate's /scan with a script body and an array of MCP HTTP
endpoints. The gate forwards the child's JSON output string or error field.
Direct router requests to /run return the printed bytes. Scripts can await
codemode tool functions, extract(text, fields) and decide(state, questions).
The host discovers the MCP schemas and dispatches calls. QuickJS runs the
script without host filesystem, network or environment bindings.
