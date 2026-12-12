# Garage storage audit, 12 December 2026

This review follows the manifests and reconciler on main at `e9241b4dd23b78086727b710edad26fb042f83a2`. The findings describe code paths. Cluster health and object ages were outside the measurement scope.

## High priority

### A successful bootstrap can coincide with unavailable writes

The primary store keeps two copies across three nodes. Consistent mode requires two replicas for writes and one for reads. Losing one node leaves reads available, but partitions assigned to that node cannot acknowledge writes until both replicas answer. Losing both hosts of a partition also removes its read quorum. [projects/home-cluster/platform/garage/resources/garage.toml:13–23](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage.toml#L13-L23)

With an existing layout, `wait_for_nodes` counts reachable peers with hostnames. At the end of `bootstrap`, partial partition health produces a log line. Only accumulated operation failures cause the final exception. A successful job therefore gives maintainers insufficient evidence to begin further maintenance. [projects/home-cluster/platform/garage/resources/garage_init.py:542–557](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L542-L557). [projects/home-cluster/platform/garage/resources/garage_init.py:1016–1022](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L1016-L1022).

Gate planned maintenance on full partition health. Keep reconciliation available during recovery. Test the maintenance check with two storage nodes up and fewer healthy partitions than total. It should block a second drain even when the last bootstrap succeeded.

## Medium priority

### First layout accepts extra peers

On a fresh install, `wait_for_nodes` waits for at least the configured node count. If another named peer appears, `ensure_layout` stages every peer with capacity and uses its hostname as its zone. The lower-bound check protects against a partial first layout, but permits unintended participants. Once roles exist, the function returns after warning about any new IDs. A replacement peer therefore needs operator review before it contributes storage. [projects/home-cluster/platform/garage/resources/garage_init.py:548–556](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L548-L556). [projects/home-cluster/platform/garage/resources/garage_init.py:680–714](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L680-L714).

Require the expected hostname set and exactly one ID per hostname before staging the first layout. Test an extra peer and two IDs sharing a hostname. Neither fixture should call `UpdateClusterLayout`. Keep the existing-layout path free of automatic role replacement.

### A busy prefix can starve later expiry work

`expire_by_receipt` pages through objects and stops at a deadline. It tests upload time first, then checks creation metadata for newer uploads. It returns counts and a completion flag without a resume position. `bootstrap` visits buckets in sorted order with one deadline per group. Repeated scans of retained objects at the front can leave later objects untouched by the sweep. [projects/home-cluster/platform/garage/resources/garage_init.py:372–422](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L372-L422). [projects/home-cluster/platform/garage/resources/garage_init.py:991–1011](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L991-L1011).

The snapshots profile relies on a daily rule for actor prefixes. The primary store sweeps retired actor prefixes at six hours. A delayed retired sweep can therefore retain data past six hours. [projects/home-cluster/platform/garage/resources/garage_init.py:231–249](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L231-L249). [projects/home-cluster/platform/garage/resources/garage_init.py:254–265](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L254-L265).

Persist a scan position per bucket and prefix. Wrap after a full pass. Test two runs with an artificial deadline and a first page of young objects. The second run should reach an expired object on the next page and preserve objects outside the prefix.

### Removing a claim can leave a usable key

`discover_grants` reads protected claims and checks the bucket owner's access ceiling. A present claim exceeding that ceiling triggers revocation. A removed claim drops out of the listing. The grant loop then has no entry for that key. Factory Secrets survive ordinary pruning, so removing the declaration alone can leave both the credential and its Garage grant. [projects/home-cluster/platform/garage/resources/garage_init.py:881–924](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L881-L924). [projects/home-cluster/platform/garage/resources/garage_init.py:980–990](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L980-L990). [projects/factory/buckets/resources/keys.yaml:7–34](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/buckets/resources/keys.yaml#L7-L34).

Record issued claim keys and revoke a removed claim's key after a complete, successful inventory. Test removal of one of two claims. Verify only its key loses access. Simulate a failed second inventory page and verify neither key changes on that evidence.

## Low priority

### A missing Secret can hide an incomplete grant

Factory supplies named Secret shells. Its Role permits get and update on two names. The Discord Role lists five names, including separate viewer and sharing credentials. Garage enforces bucket access separately. `ensure_grant` removes previous bucket rights and denies unwanted permissions before granting the requested rights. [projects/factory/buckets/resources/keys.yaml:7–48](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/buckets/resources/keys.yaml#L7-L48). [projects/factory/buckets/resources/discord.yaml:26–88](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/buckets/resources/discord.yaml#L26-L88). [projects/home-cluster/platform/garage/resources/garage_init.py:810–847](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L810-L847).

If the destination Secret has yet to sync, `ensure_grant` logs the missing name and returns. The caller records only exceptions as failures. The consumer can remain without credentials after a successful job. [projects/home-cluster/platform/garage/resources/garage_init.py:759–768](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L759-L768). [projects/home-cluster/platform/garage/resources/garage_init.py:980–990](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/garage/resources/garage_init.py#L980-L990).

Report the missing destination as a retryable grant failure. Test a missing shell alongside a valid shell. The job should fill the valid shell and report the missing grant until its shell appears.

This document requires no cluster resources to install. Reverting it removes the audit alone.
