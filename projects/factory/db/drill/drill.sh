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
# garage-init fills BUCKET in the read-only recovery Secret.
sed "s|@DESTINATION@|$ARCHIVE_SCHEME://$BUCKET/|" "$(dirname "$0")/recovery.yaml" |
	kubectl create -f - # ratchet-allow: kubectl-mutate (weekly recovery from the Git-managed scratch manifest)
kubectl wait --for=condition=Ready --timeout=45m "$cluster"
result=$(kubectl exec scratch-1 -c postgres -- psql -XAt -v ON_ERROR_STOP=1 -U postgres -d itsaplan \
	-c 'SELECT EXISTS (SELECT 1 FROM public."user")')
if [ "$result" != t ]; then
	echo 'Restored itsaplan user table is empty' >&2
	exit 1
fi
echo 'Restored itsaplan user table contains data'
