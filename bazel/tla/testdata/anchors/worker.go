// Package anchors is a lint fixture. Nothing builds it.
package anchors

type Worker struct{}

// ClaimJob takes the job for this worker.
func (w *Worker) ClaimJob(id string) bool {
	return claimJob(id)
}

func claimJob(id string) bool {
	return id != ""
}
