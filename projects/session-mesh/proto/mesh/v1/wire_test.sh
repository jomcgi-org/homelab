#!/usr/bin/env bash
# Decode fixed v1 wire samples to catch field renumbering and lost presence.
set -euo pipefail

protoc="$1"
root=projects/session-mesh/proto
check_wire() {
	local type="$1" bytes="$2"
	printf '%b' "$bytes" |
		"$protoc" -I "$root" -I "$(dirname "$protoc")/../include" \
			--decode="mesh.v1.$type" "$root"/mesh/v1/*.proto >"$TEST_TMPDIR/decoded"
	diff -u - "$TEST_TMPDIR/decoded"
}

# An attested topic and an explicit epoch of zero must survive verification.
check_wire VerifyCallerResponse '\x0a\x07\x0a\x01t\x32\x02\x18\x01\x10\x00' <<'EOF_SAMPLE'
principal {
  tenant_id: "t"
  attested_topics {
    source: ATTESTED
  }
}
session_epoch: 0
EOF_SAMPLE

# Zero cap and absent cap have different meanings.
check_wire ReserveRequest '\x0a\x01r\x28\x00' <<'EOF_SAMPLE'
request_id: "r"
jti_cap: 0
EOF_SAMPLE
check_wire ReserveRequest '\x0a\x01r' <<'EOF_SAMPLE'
request_id: "r"
EOF_SAMPLE
check_wire ReserveRequest '\x0a\x01r\x68\x01' <<'EOF_SAMPLE'
request_id: "r"
incurred: true
EOF_SAMPLE

# A final settlement can still hold unresolved attempts.
check_wire SettleRequest '\x10\x01\x18\x02\x20\x03\x28\x04\x3a\x01a\x40\x01' <<'EOF_SAMPLE'
fencing_epoch: 1
settle_seq: 2
spent_units: 3
authorized_through_units: 4
unresolved_attempt_ids: "a"
final: true
EOF_SAMPLE

# A swap of the two paths would move budget the wrong way.
check_wire AllocateRequest '\x0a\x01r\x12\x01p\x1a\x01c\x20\x05\x2a\x01w' <<'EOF_SAMPLE'
request_id: "r"
parent_path: "p"
child_path: "c"
amount_units: 5
reason: "w"
EOF_SAMPLE
check_wire TransferRequest '\x0a\x01r\x12\x01f\x1a\x01t\x20\x05\x2a\x01w' <<'EOF_SAMPLE'
request_id: "r"
from_path: "f"
to_path: "t"
amount_units: 5
reason: "w"
EOF_SAMPLE
check_wire ReclaimRequest '\x0a\x01r\x12\x01c\x1a\x01p\x22\x01w' <<'EOF_SAMPLE'
request_id: "r"
child_path: "c"
parent_path: "p"
reason: "w"
EOF_SAMPLE
