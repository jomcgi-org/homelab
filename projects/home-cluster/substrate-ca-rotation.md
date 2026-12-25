# Rehearse a Substrate CA rotation

The current roots come from the rotation of 2026-12-03 (HOME-1426) and expire on 2027-12-03. HOME-714 covers the local exercise. HOME-81 owns any separately reviewed factory change. Keep its existing permissions and approval requirements.

## Inventory and ownership

The factory cluster operator owns the generated Secrets. The component owners below must confirm signer and verifier convergence for their pool.

| Namespace | Secret | Signing component | Verification boundary |
| --- | --- | --- | --- |
| podcertificate-controller-system | service-dns-ca-pool | podcertificate controller | Clients checking service DNS certificates |
| podcertificate-controller-system | pod-identity-ca-pool | podcertificate controller | Peers checking pod identities |
| podcertificate-controller-system | postgres-ca-pool | podcertificate controller | Database TLS peers using the Postgres signer |
| ate-system | actor-id-ca-pool | ate-api-server | Egress gateway reads the separate actor-id-ca-certs bundle |
| ate-system | egress-mitm-ca-pool | Egress gateway reads tls.crt and tls.key | ate-controller publishes the egress-mitm.ate.dev trust bundle to actors |

Each pool holds one ECDSA P-384 CA. The [rotation of 2026-12-03](README.md#p-384-ca-pools-and-leaf-keys-home-1426) added it and then removed the older Ed25519 or P-256 CA. The actor JWT pool has a separate lifecycle. See [bootstrap-substrate.sh](bootstrap-substrate.sh).

## Support in the deployed programs, checked 2026-12-25

The podcertificate controller signs the first three pools with [release v1.1.0](https://github.com/agent-substrate/substrate/blob/16a64bfcacc70d0c151d3a4be810fe87632f34a5/internal/localca/localca.go). `ate-api-server` signs the actor pool with [fork `d2077e5332da`](https://github.com/jomcgi-org/substrate/blob/d2077e5332da5ec542503976c20f052690d3a1b6/internal/localca/localca.go). Both sign with the CA that `ActiveForSigning` names, or with the first CA when that field is empty. The [admin commands](https://github.com/jomcgi-org/substrate/blob/d2077e5332da5ec542503976c20f052690d3a1b6/cmd/kubectl-ate/internal/cmd/admin.go) of the fork create a CA pool, but they add, activate and remove JWT keys only. Check this again before a live change.

## Procedure for one pool
<!-- invariant: CLUS-6 -->

1. **Baseline.** Record the pool ID, public root fingerprints, validity, active signer and latest possible leaf expiry. Check an existing leaf against the mounted bundle. Preserve a restricted, restorable copy of the pool and associated projections. Stop here if ownership, backups or the active ID cannot be verified.
   Before starting, require old-root NotAfter to exceed both the latest existing old-leaf expiry plus clock skew and the current time plus worst-case trust propagation, signer convergence, maximum old-leaf lifetime and clock skew. The deployed actor worker signer issues one-hour leaves even when the root has less than an hour left. Verify the lifetime for the selected signer. Recalculate the margin before cutover or rollback and whenever convergence stalls.

   **Missed window.** Stop old issuance on every replica and treat continuity as at risk. Under the separately approved recovery change, distribute and verify both roots, bring up only new-root signers, and renew or replace every affected leaf, including disconnected consumers before they return to service. Reload the replacements and verify their issuers and handshakes on each peer. An expired root cannot validate an old leaf merely because it remains published. Keep both roots until the retirement deadline below.

2. **Expand trust.** Append a fresh CA with a distinct ID, of the same key type or of ECDSA P-384 (`make-ca-pool --key-type ECDSAP384` from the fork CLI) to CAs and explicitly select the old ID. Publish every RootCertificateDER as a PEM root. For actor identity, refresh actor-id-ca-certs as in bootstrap. For interception, leave the gateway TLS pair on the old CA. Check both fingerprints at every consuming replica and an old-leaf handshake before proceeding. If propagation fails, keep signing with the old CA and restore the baseline while no new leaves exist.
3. **Switch signing.** Preserve both CAs and change ActiveForSigning to the new ID. For interception also replace the gateway TLS pair together with the matching new certificate and key. Verify signer reload on every replica by checking the issuer of fresh leaves. Verify old and new leaves against the actual consumer bundles. If either fails and the baseline validity gate still passes, switch back to the old signer and matching TLS pair, retain both roots and repeat the propagation checks. Otherwise follow the missed-window recovery.
4. **Drain.** Record when the last replica stopped old issuance. Wait beyond the latest old-leaf NotAfter plus clock skew, or use last possible old issuance plus a verified maximum lifetime and skew. A rollback that resumes old issuance resets the deadline. If expiry cannot be bounded, retain both roots.
5. **Retire.** Remove the old CA from the pool and republish trust. Confirm only the new fingerprint at each consumer, successful new-leaf verification and rejection of the old chain. If consumers fail, restore the dual-root pool and bundles with the new signer selected. Confirm convergence before retrying.

## Local evidence

Run `bash projects/home-cluster/rehearse-substrate-ca.sh` with Bash, jq and OpenSSL 3. It uses a private temporary directory and models the actor pool JSON and its public PEM projection. It signs leaves from the selected entries, checks both during overlap, advances the verification clock two days past issuance, and checks the five-day leaf after retirement. A final check at the original time isolates old-root removal from one-day leaf expiry. Expected negative checks report certificate expiry and then an unavailable local issuer. Exit zero means all assertions passed. Cluster reconciliation and process reload require the per-replica checks above.
