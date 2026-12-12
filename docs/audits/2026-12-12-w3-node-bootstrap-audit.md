# Home cluster node bootstrap audit

This review follows the bootstrap entry point at revision `9f36a942`. The checks below specify expected results for future changes. They use disposable hosts or fixtures. Live node state is unverified.

## High priority

### Keep the last working firewall file

The ruleset creates, deletes and recreates only its own table in one batch. An active service reload submits that batch directly. A rejected batch preserves the running table. A service stop explicitly deletes it. The installer copies the candidate over the boot file before calling `reload-or-restart`. A rejected update can therefore leave working runtime rules and a broken boot file. [Ruleset](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/factory-firewall.nft#L4-L16), [service actions](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/factory-firewall.service#L8-L18), [install order](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/install-node.sh#L47-L53).

Stage the candidate beside the installed file. Check it with `nft -c -f`, apply the batch, then rename the accepted file into place. Keep the previous version for recovery from a valid rule that blocks intended traffic. This adds a short interval when a reboot restores the previous version. On a disposable host, start with the table absent, reload twice, then submit a malformed candidate. Compare the active rules, boot file digest and an unrelated table after rejection. Verify management connectivity after a valid reload and reboot.

### Distinguish first registration from recovery

`wait_node` treats any failed Cilium lookup as grounds to check registration alone. An existing node object can satisfy that check while its server recovers. The join loop can then restart the next server early. Fresh installs need the registration path because bootstrap precedes CNI installation. [Readiness loop and callers](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/bootstrap-nodes.sh#L28-L61).

Select the readiness mode before the first restart. Accept an explicit absent DaemonSet for initial setup and retry lookup errors. This can pause a rollout during API trouble. Stub SSH so the lookup fails transiently while the node exists and reports NotReady. Assert the next install waits for Ready on an established cluster. Test initial registration separately.

### Publish the admin kubeconfig atomically

The output redirection truncates the destination before SSH finishes. A transfer failure can destroy an existing configuration. A fresh file takes permissions from the caller's umask until the later chmod. [Bootstrap output pipeline](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/bootstrap-nodes.sh#L63-L68).

Write to a mode-0600 temporary file in the destination directory. Validate the configuration before replacing the old file by rename. This requires temporary space and cleanup on error. With a synthetic configuration and a failed SSH transfer, verify the old bytes survive. Verify mode 0600 from file creation on a successful run.

## Medium priority

### Preserve rendered authentication settings across retries

The installer copies the shared k3s configuration and authentication file, then forces a restart in both modes. This applies startup settings even when the binary stays the same. It also restarts every unchanged server. Bootstrap runs the authentication sync only after the installs and two successful lookups. An interrupted rerun can leave the base authentication file where a rendered file existed. [Configuration install](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/install-node.sh#L106-L121), [restart](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/install-node.sh#L135-L144), [sync gate](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/bootstrap-nodes.sh#L70-L73), [render and apply](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/sync-internal-auth.sh#L263-L290).

Give the sync step ownership of the rendered file. Seed the base file on first install and reconcile template changes with the trust bundle on established nodes. This requires distinguishing initial setup from a temporary lookup failure. Test a second install with an existing rendered file and an unavailable bundle. Verify the rendered digest survives and the command reports deferred reconciliation.

### Check the live agent label

Bootstrap sets the role according to the node's position. The installer adds or removes the role drop-in. The label applies at registration, so changing the file alone can leave the old scheduling role on an existing Node. [Role selection](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/bootstrap-nodes.sh#L48-L60), [file ownership](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/install-node.sh#L115-L122), [registration semantics](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/k3s-agent-pool.yaml#L4-L11).

Compare the intended role with the registered label after readiness. Report mismatches before changing placement. This adds an API read and leaves correction to the operator. Test both role transitions on an already registered fixture and verify each mismatch appears even when the file matches.

### Narrow the session issuer's API authority

The socket admits its configured group and limits concurrent connections. Each accepted connection starts the helper under systemd filesystem and network restrictions. The helper checks the host and argument count, uses a fixed command and requests 600 seconds. It reads the admin kubeconfig even though its command needs one token subresource. [Socket](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/factory-session-token.socket#L4-L13), [unit](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/factory-session-token@.service#L4-L16), [request and subprocess](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/factory-session-token.py#L9-L46).

Provision a dedicated issuer identity with permission to create tokens only for the intended service account. This adds a credential to provision and rotate before enabling the socket. Verify allowed and denied service-account names through authorization checks using that identity. Verify an authorized local client receives an ExecCredential and an unrelated local account cannot connect. Use synthetic credentials in tests and inspect only status and expiry.

## Low priority

### Bound total client wait time

The client caps response size and checks the ExecCredential fields. Its socket timeout applies to each receive operation. A succession of partial reads can exceed the nominal 15 seconds overall. [Client receive loop](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/factory-session-token-client.py#L8-L45).

Use a monotonic deadline and set each read timeout to the remaining duration. This can reject a slow response that would eventually complete. Test with a fake clock and delayed fragments. Require termination at the total deadline and acceptance of a complete response within it.

### Reconcile the KSM drop-in after package removal

The installer calls `ksm-off.sh`. The script installs a tmpfiles setting and adds a post-start override when the QEMU unit exists. It verifies the immediate sysfs value when the kernel exposes KSM. Writing zero stops further merging and leaves previously merged pages intact. The absent-unit branch leaves any earlier override on disk. The existing absent-unit test starts with a clean directory. [Installer](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/install-node.sh#L44-L45), [KSM setup and undo](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/ksm-off.sh#L7-L45), [package fixtures](https://github.com/jomcgi-org/homelab/blob/9f36a9422d7701d73ab528d8db70e5e461fb62d6/projects/home-cluster/nodes/node_ksm_off_test.py#L82-L101).

Remove only the managed override when the unit disappears and reload systemd after that change. This loses the dormant override if QEMU returns before bootstrap runs again. Extend the fixture to install with QEMU, remove the unit and rerun in the same directory. Verify the override disappears while tmpfiles still requests zero. On a disposable KSM-capable host, verify zero after boot and after QEMU starts.
