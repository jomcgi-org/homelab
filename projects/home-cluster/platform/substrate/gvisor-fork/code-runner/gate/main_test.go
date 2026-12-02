package main

import (
	"context"
	"errors"
	"testing"
)

type resumeProbe struct {
	actorAPI
	resumed bool
}

func (p *resumeProbe) Resume(_ context.Context, name string) (actor, error) {
	p.resumed = true
	return actor{Name: name}, nil
}

func TestResumeRequiresAttachedPolicy(t *testing.T) {
	for _, attachErr := range []error{nil, errors.New("policy refused")} {
		probe := new(resumeProbe)
		attached := false
		api := policyAPI{probe, func(_ context.Context, name string) error {
			if name != "child" || probe.resumed {
				t.Fatal("attachment must precede child resume")
			}
			attached = true
			return attachErr
		}}
		_, err := api.Resume(context.Background(), "child")
		if !attached || !errors.Is(err, attachErr) || probe.resumed != (attachErr == nil) {
			t.Fatalf("attach=%v resume=%v err=%v", attachErr, probe.resumed, err)
		}
	}
}
