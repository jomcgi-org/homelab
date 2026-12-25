package ateapi

import (
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

func TestCreateActorEgressPolicyWireFormat(t *testing.T) {
	req := &CreateActorEgressPolicyRequest{
		Actor: &ObjectRef{
			Atespace: "factory-r-homelab",
			Name:     "turn-abc-0",
		},
		EgressPolicy: &EgressPolicy{
			Metadata: &ResourceMetadata{
				Atespace: "factory-r-homelab",
				Name:     "default",
			},
			Rules: []*EgressRule{
				{
					Http: &HttpRule{
						Hostnames: []string{
							"factory-artifacts.factory.svc",
							"factory-broker.factory.svc",
						},
						Ports: &Ports{Numbers: []int32{8080}},
						Effects: &HttpRuleEffects{
							ReplaceHeaders: []*CredentialHeader{
								{
									Header: "Authorization",
									Prefix: "Bearer ",
									ActorJwt: &ActorJwtSource{
										Audiences:         []string{"factory-artifacts"},
										ExpirationSeconds: 900,
									},
								},
							},
						},
					},
				},
				{
					Https: &HttpsRule{
						Hostnames: []string{"api.example.com"},
						Ports:     &Ports{Numbers: []int32{443}},
						Effects: &HttpRuleEffects{
							ReplaceHeaders: []*CredentialHeader{
								{
									Header:        "Authorization",
									Prefix:        "Bearer ",
									CredentialUri: "ate-secret://k8s/default/api-token",
								},
							},
						},
					},
				},
				{
					TlsPassthrough: &TlsPassthroughRule{
						Hostnames: []string{"factory-run.factory.svc"},
						Ports:     &Ports{All: &AllPorts{}},
					},
				},
			},
		},
	}

	raw, err := proto.Marshal(req)
	if err != nil {
		t.Fatalf("Marshal(CreateActorEgressPolicyRequest): %v", err)
	}

	var decoded CreateActorEgressPolicyRequest
	if err := proto.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal(CreateActorEgressPolicyRequest): %v", err)
	}
	if !proto.Equal(req, &decoded) {
		t.Fatalf("round-trip mismatch:\ngot:  %v\nwant: %v", &decoded, req)
	}

	// Verify top-level wire field numbers match upstream substrate ateapi.proto:
	// field 1 = actor (bytes), field 2 = egress_policy (bytes).
	seen := map[protowire.Number]protowire.Type{}
	for b := raw; len(b) > 0; {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			t.Fatalf("ConsumeTag error: %v", protowire.ParseError(n))
		}
		b = b[n:]
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			t.Fatalf("ConsumeFieldValue error: %v", protowire.ParseError(m))
		}
		seen[num] = typ
		b = b[m:]
	}
	if seen[1] != protowire.BytesType || seen[2] != protowire.BytesType || len(seen) != 2 {
		t.Fatalf("unexpected top-level wire fields: %v", seen)
	}
}

func TestEgressPolicyCRUDRequestsAndMethodNames(t *testing.T) {
	if got, want := Control_GetActorEgressPolicy_FullMethodName, "/substrate.ateapi.v1.Control/GetActorEgressPolicy"; got != want {
		t.Fatalf("GetActorEgressPolicy method = %q, want %q", got, want)
	}
	if got, want := Control_CreateActorEgressPolicy_FullMethodName, "/substrate.ateapi.v1.Control/CreateActorEgressPolicy"; got != want {
		t.Fatalf("CreateActorEgressPolicy method = %q, want %q", got, want)
	}
	if got, want := Control_UpdateActorEgressPolicy_FullMethodName, "/substrate.ateapi.v1.Control/UpdateActorEgressPolicy"; got != want {
		t.Fatalf("UpdateActorEgressPolicy method = %q, want %q", got, want)
	}
	if got, want := Control_DeleteActorEgressPolicy_FullMethodName, "/substrate.ateapi.v1.Control/DeleteActorEgressPolicy"; got != want {
		t.Fatalf("DeleteActorEgressPolicy method = %q, want %q", got, want)
	}

	delReq := &DeleteActorEgressPolicyRequest{
		Actor:   &ObjectRef{Atespace: "factory-r-homelab", Name: "turn-abc-0"},
		Name:    "default",
		Options: &DeleteOptions{Version: 3, Uid: "egress-uid-1"},
	}
	raw, err := proto.Marshal(delReq)
	if err != nil {
		t.Fatalf("Marshal(DeleteActorEgressPolicyRequest): %v", err)
	}
	var delDecoded DeleteActorEgressPolicyRequest
	if err := proto.Unmarshal(raw, &delDecoded); err != nil {
		t.Fatalf("Unmarshal(DeleteActorEgressPolicyRequest): %v", err)
	}
	if !proto.Equal(delReq, &delDecoded) {
		t.Fatalf("DeleteActorEgressPolicyRequest mismatch:\ngot:  %v\nwant: %v", &delDecoded, delReq)
	}

	updReq := &UpdateActorEgressPolicyRequest{
		Actor: &ObjectRef{Atespace: "factory-r-homelab", Name: "turn-abc-0"},
		EgressPolicy: &EgressPolicy{
			Metadata: &ResourceMetadata{Atespace: "factory-r-homelab", Name: "default", Uid: "egress-uid-1", Version: 1},
		},
	}
	updRaw, err := proto.Marshal(updReq)
	if err != nil {
		t.Fatalf("Marshal(UpdateActorEgressPolicyRequest): %v", err)
	}
	var updDecoded UpdateActorEgressPolicyRequest
	if err := proto.Unmarshal(updRaw, &updDecoded); err != nil {
		t.Fatalf("Unmarshal(UpdateActorEgressPolicyRequest): %v", err)
	}
	if !proto.Equal(updReq, &updDecoded) {
		t.Fatalf("UpdateActorEgressPolicyRequest mismatch:\ngot:  %v\nwant: %v", &updDecoded, updReq)
	}

	getReq := &GetActorEgressPolicyRequest{
		Actor: &ObjectRef{Atespace: "factory-r-homelab", Name: "turn-abc-0"},
		Name:  "default",
	}
	getRaw, err := proto.Marshal(getReq)
	if err != nil {
		t.Fatalf("Marshal(GetActorEgressPolicyRequest): %v", err)
	}
	var getDecoded GetActorEgressPolicyRequest
	if err := proto.Unmarshal(getRaw, &getDecoded); err != nil {
		t.Fatalf("Unmarshal(GetActorEgressPolicyRequest): %v", err)
	}
	if !proto.Equal(getReq, &getDecoded) {
		t.Fatalf("GetActorEgressPolicyRequest mismatch:\ngot:  %v\nwant: %v", &getDecoded, getReq)
	}
}

func TestListActorTemplatesWireFormat(t *testing.T) {
	if got, want := Control_ListActorTemplates_FullMethodName, "/substrate.ateapi.v1.Control/ListActorTemplates"; got != want {
		t.Fatalf("ListActorTemplates method = %q, want %q", got, want)
	}

	resp := &ListActorTemplatesResponse{
		ActorTemplates: []*ActorTemplate{
			{
				Metadata: &ResourceMetadata{Atespace: "bazel-rbe", Name: "bazel-rbe-gs-abcdef012345", Uid: "tpl-uid-1"},
				Status: &ActorTemplateStatus{
					GoldenSnapshotStatus: &GoldenSnapshotStatus{
						GoldenTag: &ObjectRef{Atespace: "bazel-rbe", Name: "tpl-uid-1"},
					},
				},
			},
		},
		NextPageToken: "page-2",
	}
	raw, err := proto.Marshal(resp)
	if err != nil {
		t.Fatalf("Marshal(ListActorTemplatesResponse): %v", err)
	}
	var decoded ListActorTemplatesResponse
	if err := proto.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("Unmarshal(ListActorTemplatesResponse): %v", err)
	}
	if !proto.Equal(resp, &decoded) {
		t.Fatalf("round-trip mismatch:\ngot:  %v\nwant: %v", &decoded, resp)
	}

	// Verify ActorTemplate wire field numbers match upstream substrate ateapi.proto:
	// field 1 = metadata (bytes), field 7 = status (bytes).
	tplRaw, err := proto.Marshal(resp.ActorTemplates[0])
	if err != nil {
		t.Fatalf("Marshal(ActorTemplate): %v", err)
	}
	seen := map[protowire.Number]protowire.Type{}
	for b := tplRaw; len(b) > 0; {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			t.Fatalf("ConsumeTag error: %v", protowire.ParseError(n))
		}
		b = b[n:]
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			t.Fatalf("ConsumeFieldValue error: %v", protowire.ParseError(m))
		}
		seen[num] = typ
		b = b[m:]
	}
	if seen[1] != protowire.BytesType || seen[7] != protowire.BytesType || len(seen) != 2 {
		t.Fatalf("unexpected ActorTemplate wire fields: %v", seen)
	}
}

func TestActorLifecycleWireFormat(t *testing.T) {
	if Control_SuspendActor_FullMethodName != "/substrate.ateapi.v1.Control/SuspendActor" ||
		Control_ResumeActor_FullMethodName != "/substrate.ateapi.v1.Control/ResumeActor" {
		t.Fatal("unexpected actor lifecycle RPC name")
	}
	if DurabilityMode_DURABILITY_MODE_UNSPECIFIED != 0 || DurabilityMode_DURABILITY_MODE_SYNCHRONOUS != 1 {
		t.Fatal("unexpected durability values")
	}
	ref := &ObjectRef{Name: "n"}
	// Decode independent wire fixtures so renumbering a field breaks the test.
	for _, tc := range []struct {
		wire []byte
		want proto.Message
	}{
		{
			// actor=1, options=2 with mode=1, version=2, uid=3.
			[]byte{0x0a, 3, 0x12, 1, 'n', 0x12, 7, 0x08, 2, 0x10, 7, 0x1a, 1, 'u'},
			&SuspendActorRequest{Actor: ref, Options: &SuspendOptions{
				Mode: DurabilityMode_DURABILITY_MODE_ASYNCHRONOUS, Version: 7, Uid: "u",
			}},
		},
		{
			// actor=1, options=2 with version=1, uid=2.
			[]byte{0x0a, 3, 0x12, 1, 'n', 0x12, 5, 0x08, 7, 0x12, 1, 'u'},
			&ResumeActorRequest{Actor: ref, Options: &ResumeActorRequest_Options{Version: 7, Uid: "u"}},
		},
		{
			// actor=1, status=5, assignment=2 with pod=4, epoch=8, activation=11.
			[]byte{0x0a, 12, 0x2a, 10, 0x12, 8, 0x22, 1, 'p', 0x40, 9, 0x5a, 1, 'a'},
			&SuspendActorResponse{Actor: &Actor{Status: &ActorStatus{WorkerAssignment: &WorkerAssignment{
				WorkerPodUid: "p", WorkerEpoch: 9, ActorActivationUid: "a",
			}}}},
		},
	} {
		got := tc.want.ProtoReflect().New().Interface()
		if err := proto.Unmarshal(tc.wire, got); err != nil || !proto.Equal(got, tc.want) {
			t.Errorf("%T: got %v, %v, want %v", tc.want, got, err, tc.want)
		}
	}
}

func TestActorStatusForkWireFormat(t *testing.T) {
	// ActorStatus.fork is field 1000. ActorFork.role is field 1.
	wire := protowire.AppendTag(nil, 1000, protowire.BytesType)
	wire = protowire.AppendBytes(wire, []byte{0x08, 1})
	var status ActorStatus
	if err := proto.Unmarshal(wire, &status); err != nil {
		t.Fatal(err)
	}
	if got := status.GetFork().GetRole(); got != ForkRole_FORK_ROLE_SEED {
		t.Errorf("fork role = %v, want seed", got)
	}
}
