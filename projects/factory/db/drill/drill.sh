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
# PostgreSQL ends recovery with an error if the archive holds no transaction
# after this target. SQL cannot check freshness later: CNPG restarts the server
# after recovery, and a restart clears pg_last_xact_replay_timestamp().
# Archiving can stop for hours while a node is down, so allow the archive a day.
target=$(date -u -d '24 hours ago' +%Y-%m-%dT%H:%M:%SZ)
sed "s|@TARGET@|$target|" "$(dirname "$0")/recovery.yaml" |
	kubectl create -f - # ratchet-allow: kubectl-mutate (weekly recovery from the Git-managed scratch manifest)
# CNPG calls the Cluster unrecoverable when its restore fails. The kubelet still
# repeats the restore without limit, and each try keeps one more copy of the
# database. Stop there: the Job tries again with an empty volume. Stop after 30
# minutes too, because the Job deadline deletes the pod together with its log.
# The shell runs the TERM trap only between commands, so poll in short steps.
polls=0
phase=
until [ "$phase" = 'Cluster in healthy state' ]; do
	polls=$((polls + 1))
	if [ "$phase" = 'Cluster is unrecoverable and needs manual intervention' ] || [ "$polls" -gt 360 ]; then
		echo "Recovery failed in phase '$phase'. The archive must hold a transaction later than $target." >&2
		kubectl logs scratch-1 -c bootstrap-instance --previous --tail=50 >&2 || true
		# Only this container logs the errors of Barman and Garage.
		kubectl logs scratch-1 -c plugin-barman-cloud --tail=50 >&2 || true
		exit 1
	fi
	sleep 5
	phase=$(kubectl get "$cluster" -o jsonpath='{.status.phase}') || true
done
query() {
	kubectl exec scratch-1 -c postgres -- psql -XAt -v ON_ERROR_STOP=1 -U postgres -d "$1" -c "$2"
}
# These tables always hold rows, so an empty one means lost data.
for table in itsaplan:user factory_hindsight:memory_units factory_discord_hindsight:memory_units; do
	result=$(query "${table%:*}" "SELECT EXISTS (SELECT 1 FROM public.\"${table#*:}\")")
	if [ "$result" != t ]; then
		echo "Restored table ${table#*:} in ${table%:*} is empty" >&2
		exit 1
	fi
done
# Replay reads only the pages that it changes. Dump every database, so that an
# unreadable row elsewhere fails the drill too. A dump can outlast the 30 seconds
# between TERM and KILL, and TERM ends a wait but not a foreground command.
databases=$(query postgres 'SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate')
for database in $databases; do
	kubectl exec scratch-1 -c postgres -- pg_dump -U postgres -d "$database" -f /dev/null &
	wait "$!"
done
echo "Replay passed $target, and every table of every database is readable"
