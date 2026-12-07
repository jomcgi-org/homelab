package reaper

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	core "k8s.io/client-go/kubernetes/typed/core/v1"
)

type placement struct{ namespace, pod, uid string }

// Decode the small subset of the pinned ateapi.v1.Actor wire schema we need.
// Absent, unknown or malformed fields cannot authorize an action.
func field(msg []byte, number protowire.Number, typ protowire.Type) []byte {
	for len(msg) > 0 {
		n, t, k := protowire.ConsumeTag(msg)
		if k < 0 {
			return nil
		}
		msg = msg[k:]
		size := protowire.ConsumeFieldValue(n, t, msg)
		if size < 0 {
			return nil
		}
		if n == number && t == typ {
			if t == protowire.BytesType {
				b, _ := protowire.ConsumeBytes(msg)
				return b
			}
			return msg[:size]
		}
		msg = msg[size:]
	}
	return nil
}
func bytesField(msg []byte, n protowire.Number) []byte { return field(msg, n, protowire.BytesType) }
func intField(msg []byte, n protowire.Number) uint64 {
	v, _ := protowire.ConsumeVarint(field(msg, n, protowire.VarintType))
	return v
}

func actorPlacement(proto []byte) (placement, uint64, time.Time) {
	status := bytesField(proto, 5)
	w := bytesField(status, 2)
	updated := bytesField(bytesField(proto, 1), 6)
	return placement{string(bytesField(w, 1)), string(bytesField(w, 3)), string(bytesField(w, 4))}, intField(status, 1), time.Unix(int64(intField(updated, 1)), int64(intField(updated, 2)))
}

// CoderWorkerPod reports whether pod is named as a worker of the coder pool.
// The pool moves from homelab-codex to factory-agents (HOME-1388), so both
// names stay valid until the old pool is gone.
func CoderWorkerPod(pod string) bool {
	return strings.HasPrefix(pod, "homelab-codex-") || strings.HasPrefix(pod, "factory-agents-")
}

func (p placement) allowed() bool {
	return p.uid != "" && ((p.namespace == "factory-r-homelab" && CoderWorkerPod(p.pod)) || (p.namespace == "factory-r-homelab-review" && strings.HasPrefix(p.pod, "homelab-reviewer-")))
}

func suspendExpired(p placement, state uint64, updated, now time.Time) bool {
	return p.allowed() && state == 3 && updated.Unix() > 0 && now.Sub(updated) > 5*time.Minute
}

// CurrentCrash checks the live actor before the connector acts on a recorded loss.
func CurrentCrash(ctx context.Context, actors *sql.DB, space, session, uid string, version int64) (bool, error) {
	var proto []byte
	err := actors.QueryRowContext(ctx, `SELECT proto FROM public.scoped_reaper_actors() WHERE atespace=$1 AND name=$2`, space, "session-"+session).Scan(&proto)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	meta := bytesField(proto, 1)
	_, state, _ := actorPlacement(proto)
	return state == 5 && bytesField(bytesField(proto, 5), 2) == nil && string(bytesField(meta, 3)) == uid && int64(intField(meta, 4)) == version, nil
}

// Scan observes worker assignments and records pod disappearance for the connector.
// Worker deletions go through lease, which checks the reaper's writer epoch
// and journals each one under a stable operation ID.
func Scan(ctx context.Context, actors, journal *sql.DB, pods core.PodsGetter, lease *Lease) error {
	// Capture eligible attempt identities before opening the actor snapshot.
	// A continuation accepted during a scan needs a new placement observation.
	attempts, err := journal.QueryContext(ctx, `SELECT id,kagent_namespace,context_id FROM delivery_attempt
		WHERE context_id IS NOT NULL AND state IN ('accepted','ambiguous')`)
	if err != nil {
		return err
	}
	// invariant: HOME-430-1
	type actorKey struct{ atespace, name string }
	currentAttempts := make(map[actorKey][]int64)
	defer attempts.Close()
	for attempts.Next() {
		var id int64
		var key actorKey
		if err := attempts.Scan(&id, &key.atespace, &key.name); err != nil {
			return err
		}
		key.name = "session-" + key.name
		currentAttempts[key] = append(currentAttempts[key], id)
	}
	if err := attempts.Err(); err != nil {
		return err
	}
	rows, err := actors.QueryContext(ctx, `SELECT atespace,name,proto FROM public.scoped_reaper_actors()`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var errs []error
	for rows.Next() {
		var key actorKey
		var proto []byte
		if err := rows.Scan(&key.atespace, &key.name, &proto); err != nil {
			return err
		}
		p, state, updated := actorPlacement(proto)
		// A broker-authenticated call can identify the worker incarnation
		// even if the first scan sees only its later crashed revision.
		if state == 5 && bytesField(bytesField(proto, 5), 2) == nil && len(currentAttempts[key]) == 1 {
			metadata := bytesField(proto, 1)
			uid, version := string(bytesField(metadata, 3)), int64(intField(metadata, 4))
			if uid != "" && version > 0 && updated.Unix() > 0 {
				var current bool
				err := actors.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM public.scoped_reaper_actors() WHERE atespace=$1 AND name=$2 AND proto=$3)`, key.atespace, key.name, proto).Scan(&current)
				if err == nil && current {
					_, err = journal.ExecContext(ctx, `INSERT INTO unassigned_worker_loss
						(attempt_id,session_id,actor_uid,actor_version,crashed_at)
						SELECT id,context_id,actor_uid,$5,$6 FROM accepted_actor_call
						WHERE id=$1 AND kagent_namespace=$2 AND 'session-' || context_id=$3
						AND actor_uid=$4 AND last_call < $6
						ON CONFLICT (attempt_id) DO UPDATE
						SET actor_version=excluded.actor_version, crashed_at=excluded.crashed_at
						WHERE unassigned_worker_loss.actor_uid=excluded.actor_uid
						  AND unassigned_worker_loss.session_id=excluded.session_id
						  AND unassigned_worker_loss.actor_version < excluded.actor_version`,
						currentAttempts[key][0], key.atespace, key.name, uid, version, updated)
				}
				if err != nil {
					errs = append(errs, err)
				}
			}
		}
		if !p.allowed() {
			continue
		}
		session := strings.TrimPrefix(key.name, "session-")
		for _, id := range currentAttempts[key] {
			_, err := journal.ExecContext(ctx, `INSERT INTO scoped_worker_fence(attempt_id,session_id,namespace,pod,uid)
    SELECT id,context_id,$2,$3,$4 FROM delivery_attempt WHERE id=$5 AND context_id=$1 AND state IN ('accepted','ambiguous')
    ON CONFLICT(attempt_id) DO UPDATE SET namespace=excluded.namespace,pod=excluded.pod,uid=excluded.uid
    WHERE scoped_worker_fence.gone_at IS NULL AND scoped_worker_fence.uid<>excluded.uid`, session, p.namespace, p.pod, p.uid, id)
			if err != nil {
				errs = append(errs, err)
			}
		}

		if suspendExpired(p, state, updated, time.Now()) {
			// Re-read the row immediately before acting. Both the state and the
			// assignment must still be the revision that exceeded the deadline.
			var current bool
			err = actors.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM public.scoped_reaper_actors() WHERE atespace=$1 AND name=$2 AND proto=$3)`, key.atespace, key.name, proto).Scan(&current)
			if err == nil && current {
				version := int64(intField(bytesField(proto, 1), 4))
				op := fmt.Sprintf("%s/%s/%s/%d", p.namespace, p.pod, p.uid, version)
				var fresh bool
				if fresh, err = lease.begin(ctx, op, p, version); err == nil && fresh {
					uid := types.UID(p.uid)
					err = pods.Pods(p.namespace).Delete(ctx, p.pod, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
					outcome := "deleted"
					switch {
					case apierrors.IsNotFound(err):
						outcome, err = "absent", nil
					case err != nil:
						outcome = "error: " + err.Error()
					}
					if ferr := lease.finish(op, outcome); ferr != nil {
						errs = append(errs, ferr)
					}
				}
			}
			if err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, err)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	evidence, err := journal.QueryContext(ctx, `SELECT f.attempt_id,a.kagent_namespace,f.session_id,f.namespace,f.pod,f.uid FROM scoped_worker_fence f JOIN delivery_attempt a ON a.id=f.attempt_id WHERE f.gone_at IS NULL AND a.state IN ('accepted','ambiguous')`)
	if err != nil {
		return err
	}
	defer evidence.Close()
	for evidence.Next() {
		var id int64
		var atespace, session string
		var p placement
		if err := evidence.Scan(&id, &atespace, &session, &p.namespace, &p.pod, &p.uid); err != nil {
			return err
		}
		pod, err := pods.Pods(p.namespace).Get(ctx, p.pod, metav1.GetOptions{})
		if apierrors.IsNotFound(err) || (err == nil && string(pod.UID) != p.uid) {
			// The journal may outlive a worker assignment. A live replacement or
			// a clean suspension supersedes the old pod's disappearance.
			var latest []byte
			err = actors.QueryRowContext(ctx, `SELECT proto FROM public.scoped_reaper_actors() WHERE atespace=$1 AND name=$2`, atespace, "session-"+session).Scan(&latest)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				errs = append(errs, err)
				continue
			}
			assigned, state, _ := actorPlacement(latest)
			if assigned != p && !(state == 5 && assigned == (placement{})) {
				continue
			}
			metadata := bytesField(latest, 1)
			actorUID, version := string(bytesField(metadata, 3)), int64(intField(metadata, 4))
			if actorUID == "" || version <= 0 {
				continue
			}
			_, err = journal.ExecContext(ctx, `UPDATE scoped_worker_fence SET gone_at=now(), actor_uid=$3, actor_version=$4 WHERE attempt_id=$1 AND uid=$2 AND gone_at IS NULL`, id, p.uid, actorUID, version)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(append(errs, evidence.Err())...)
}

// ClaimedWorker returns the assigned worker of an actor under a kagent
// quiescence claim: always while the actor is suspending, and while it runs
// only when stale is set. A suspend that fails before Substrate takes the
// actor lease (for example, the Substrate database is unreachable) leaves the
// actor running, and kagent keeps the claim with no retry. Only a claim older
// than kagent's own suspend deadline may set stale.
func ClaimedWorker(proto []byte, stale bool) (string, string, string, bool) {
	p, state, _ := actorPlacement(proto)
	return p.namespace, p.pod, p.uid, p.allowed() && (state == 3 || stale && state == StateRunning)
}
