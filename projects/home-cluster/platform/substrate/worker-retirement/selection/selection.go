package retirementselection

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// Select one idle pod per ReplicaSet at a time, independent of informer order.
func Candidate(pod *corev1.Pod, rs types.UID, peers []any, desired int) bool {
	if pod.Annotations["controller.kubernetes.io/pod-deletion-cost"] != "0" {
		return false
	}
	active := 0
	for _, obj := range peers {
		peer := obj.(*corev1.Pod)
		owner := metav1.GetControllerOf(peer)
		if owner == nil || owner.UID != rs || peer.DeletionTimestamp != nil {
			continue
		}
		active++
		if peer.Name < pod.Name && peer.Annotations["controller.kubernetes.io/pod-deletion-cost"] == "0" {
			return false
		}
	}
	return active > desired
}
