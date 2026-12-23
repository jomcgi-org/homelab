package observe

import (
	"fmt"
	"strings"
)

// keptAnnotations are the annotations k8s_get shows. Every other
// annotation is dropped: last-applied-configuration and controller
// annotations can carry whole manifests, values or tokens.
var keptAnnotations = map[string]bool{
	"argocd.argoproj.io/sync-wave":                   true,
	"argocd.argoproj.io/sync-options":                true,
	"deployment.kubernetes.io/revision":              true,
	"kargo.akuity.io/authorized-stage":               true,
	"kubectl.kubernetes.io/restartedAt":              true,
	"cluster-autoscaler.kubernetes.io/safe-to-evict": true,
}

// Sanitize strips from a decoded object what may carry a secret or is
// noise: managedFields, annotations outside keptAnnotations, each env
// entry's literal value (its name and valueFrom reference stay), every
// envFrom, and Helm values inlined in an Argo CD Application. It walks the
// whole object, so a CRD's pod templates are stripped too. Redact runs on
// the result's strings after this.
func Sanitize(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			switch k {
			case "managedFields", "envFrom":
				delete(t, k)
				continue
			case "annotations":
				if m, ok := e.(map[string]any); ok {
					for a := range m {
						if !keptAnnotations[a] {
							delete(m, a)
						}
					}
					if len(m) == 0 {
						delete(t, k)
					}
					continue
				}
			case "env":
				if list, ok := e.([]any); ok {
					for _, item := range list {
						if m, ok := item.(map[string]any); ok {
							if _, has := m["value"]; has {
								m["value"] = Redacted
							}
						}
					}
					continue
				}
			case "helm":
				if m, ok := e.(map[string]any); ok {
					for _, f := range []string{"values", "valuesObject", "parameters", "fileParameters"} {
						delete(m, f)
					}
				}
			}
			t[k] = Sanitize(e)
		}
		return t
	case []any:
		for i, e := range t {
			t[i] = Sanitize(e)
		}
		return t
	}
	return v
}

// Summary is the short form of one object that a list returns.
func Summary(kind string, obj map[string]any) map[string]any {
	md := mapAt(obj, "metadata")
	out := map[string]any{"name": md["name"]}
	if ns, ok := md["namespace"]; ok {
		out["namespace"] = ns
	}
	out["created"] = md["creationTimestamp"]
	spec, status := mapAt(obj, "spec"), mapAt(obj, "status")
	switch kind {
	case "pods":
		out["phase"] = status["phase"]
		out["node"] = spec["nodeName"]
		ready, total, restarts := 0, 0, 0.0
		var reasons []string
		for _, c := range listAt(status, "containerStatuses") {
			cs, _ := c.(map[string]any)
			total++
			if cs["ready"] == true {
				ready++
			}
			if n, ok := cs["restartCount"].(float64); ok {
				restarts += n
			}
			for _, st := range []string{"waiting", "terminated"} {
				if r, ok := mapAt(mapAt(cs, "state"), st)["reason"].(string); ok && r != "Completed" {
					reasons = append(reasons, fmt.Sprintf("%s: %s", cs["name"], r))
				}
			}
			if r, ok := mapAt(mapAt(cs, "lastState"), "terminated")["reason"].(string); ok {
				reasons = append(reasons, fmt.Sprintf("%s last: %s", cs["name"], r))
			}
		}
		out["ready"] = fmt.Sprintf("%d/%d", ready, total)
		out["restarts"] = restarts
		if len(reasons) > 0 {
			out["reasons"] = reasons
		}
	case "deployments", "statefulsets":
		out["replicas"] = spec["replicas"]
		for _, f := range []string{"readyReplicas", "updatedReplicas", "availableReplicas"} {
			out[f] = status[f]
		}
		out["images"] = images(mapAt(mapAt(spec, "template"), "spec"))
	case "daemonsets":
		for _, f := range []string{"desiredNumberScheduled", "numberReady", "updatedNumberScheduled", "numberUnavailable"} {
			out[f] = status[f]
		}
		out["images"] = images(mapAt(mapAt(spec, "template"), "spec"))
	case "jobs":
		for _, f := range []string{"active", "succeeded", "failed", "startTime", "completionTime"} {
			out[f] = status[f]
		}
	case "cronjobs":
		out["schedule"] = spec["schedule"]
		out["suspend"] = spec["suspend"]
		out["lastScheduleTime"] = status["lastScheduleTime"]
		out["lastSuccessfulTime"] = status["lastSuccessfulTime"]
	case "events":
		io := mapAt(obj, "involvedObject")
		out["object"] = fmt.Sprintf("%v/%v", io["kind"], io["name"])
		for _, f := range []string{"type", "reason", "message", "count", "lastTimestamp", "eventTime"} {
			out[f] = obj[f]
		}
		// An event that repeats can count itself only in its series.
		if s := mapAt(obj, "series"); s["lastObservedTime"] != nil {
			out["count"], out["lastTimestamp"] = s["count"], s["lastObservedTime"]
		}
	case "nodes":
		out["unschedulable"] = spec["unschedulable"]
		out["taints"] = len(listAt(spec, "taints"))
		out["kubelet"] = mapAt(status, "nodeInfo")["kubeletVersion"]
		out["allocatable"] = status["allocatable"]
	case "applications":
		out["sync"] = mapAt(status, "sync")["status"]
		out["revision"] = mapAt(status, "sync")["revision"]
		out["health"] = mapAt(status, "health")["status"]
	case "workerpools":
		out["replicas"] = spec["replicas"]
		out["workerImage"] = spec["workerImage"]
		for _, f := range []string{"readyReplicas", "availableReplicas"} {
			out[f] = status[f]
		}
	}
	if conds := conditions(status); len(conds) > 0 {
		out["conditions"] = conds
	}
	if p, ok := status["phase"]; ok && kind != "pods" {
		out["phase"] = p
	}
	for k, v := range out {
		if v == nil {
			delete(out, k)
		}
	}
	return out
}

// conditions is each condition as "Type=Status (Reason)". Node conditions
// that are healthy are left out: a node lists several pressure conditions.
func conditions(status map[string]any) []string {
	var out []string
	for _, c := range listAt(status, "conditions") {
		m, _ := c.(map[string]any)
		typ, _ := m["type"].(string)
		st, _ := m["status"].(string)
		if strings.HasSuffix(typ, "Pressure") || typ == "NetworkUnavailable" {
			if st == "False" {
				continue
			}
		}
		s := typ + "=" + st
		if r, ok := m["reason"].(string); ok && r != "" {
			s += " (" + r + ")"
		}
		out = append(out, s)
	}
	return out
}

func images(podSpec map[string]any) []string {
	var out []string
	for _, c := range listAt(podSpec, "containers") {
		if m, ok := c.(map[string]any); ok {
			if img, ok := m["image"].(string); ok {
				out = append(out, img)
			}
		}
	}
	return out
}

func mapAt(m map[string]any, k string) map[string]any {
	if m == nil {
		return nil
	}
	v, _ := m[k].(map[string]any)
	return v
}

func listAt(m map[string]any, k string) []any {
	if m == nil {
		return nil
	}
	v, _ := m[k].([]any)
	return v
}
