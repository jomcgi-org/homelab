#!/bin/sh
set -eu

cluster=cluster.postgresql.cnpg.io/scratch
cleanup() {
	kubectl delete "$cluster" --ignore-not-found --cascade=foreground --timeout=5m # ratchet-allow: kubectl-mutate (disposable scratch Cluster in the drill namespace)
}
# Recover from a previous pod being killed before its EXIT handler ran.
cleanup
trap 'cleanup || exit 1' EXIT
trap 'exit 1' TERM INT
sed "s|@DESTINATION@|$ARCHIVE_SCHEME://$BUCKET/|" "$(dirname "$0")/store.yaml" |
	kubectl apply --server-side --field-manager=restore -f - # ratchet-allow: kubectl-mutate (reconcile the drill ObjectStore with its read-only Garage grant)
kubectl create -f "$(dirname "$0")/recovery.yaml"         # ratchet-allow: kubectl-mutate (weekly recovery from the Git-managed scratch manifest)
kubectl wait --for=condition=Ready --timeout=45m "$cluster"
result=$(kubectl exec scratch-1 -c postgres -- psql -XAt -v ON_ERROR_STOP=1 -U postgres -d itsaplan \
	-c 'SELECT EXISTS (SELECT 1 FROM public."user") AND pg_last_xact_replay_timestamp() IS NOT NULL AND now() - pg_last_xact_replay_timestamp() < interval '\''30 hours'\''')
if [ "$result" != t ]; then
	echo 'Restored itsaplan user table is empty or replay timestamp is older than 30 hours' >&2
	exit 1
fi
echo 'Restored itsaplan user table contains recent replayed data'
