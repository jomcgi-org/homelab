Build on Alpine x86_64 with the repository toolchain using `./build.sh OUT`.
This writes a loadable image archive and an ActorTemplate pinned to its digest.
Run `node --test runner.test.mjs` after installing the workspace packages.

Publish the archive to the repository named in the rendered template. In the
dev conformance Job mount that template and run `conformance/conformance.py`
with TEMPLATE=code-runner, ATESPACE=code-runner-conformance and
OTHER_ATESPACE=code-runner-conformance-other. The Job needs the fork CLI,
an active gVisor worker and the dev conformance identity. It deletes both test
atespaces during cleanup.

For serving, create the code-runner atespace, set the rendered template's
metadata.atespace to code-runner and install it there. Start a separate
egress-scan Engine gate with the arguments in pool.args, its own pod name,
scoped actor API identity and router certificate. Its waiting children need
the calling integration's egress policy before dispatch. The pool takes a
waiting child once and disables replay by setting the retry threshold above
the maximum deadline. Removing the gate and atespace retires the children
and seed. The published image remains in the registry.

POST JSON to the gate's /scan with a script body and an array of MCP HTTP
endpoints. The gate forwards the child's JSON output string or error field.
Direct router requests to /run return the printed bytes. Scripts can await
codemode tool functions, extract(text, fields) and decide(state, questions).
The host discovers the MCP schemas and dispatches calls. QuickJS runs the
script without host filesystem, network or environment bindings.
