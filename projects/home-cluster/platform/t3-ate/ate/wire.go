package ate

import (
	"fmt"

	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// gRPC full method paths for substrate.ateapi.v1.Control.
const (
	methodGetActor             = "/substrate.ateapi.v1.Control/GetActor"
	methodListActors           = "/substrate.ateapi.v1.Control/ListActors"
	methodSuspendActor         = "/substrate.ateapi.v1.Control/SuspendActor"
	methodRevertActor          = "/substrate.ateapi.v1.Control/RevertActor"
	methodGetActorEgressPolicy = "/substrate.ateapi.v1.Control/GetActorEgressPolicy"
)

// DefaultEgressPolicyName is the actor egress policy name queried from Substrate.
const DefaultEgressPolicyName = "default"

// SuspendOptions.mode enum values in substrate.ateapi.v1.
const (
	suspendModeSynchronous  uint64 = 1
	suspendModeAsynchronous uint64 = 2
)

// ActorState enum values in substrate.ateapi.v1.
const (
	actorStateUnspecified uint64 = 0
	actorStateResuming    uint64 = 1
	actorStateRunning     uint64 = 2
	actorStateSuspending  uint64 = 3
	actorStateSuspended   uint64 = 4
	actorStateCrashed     uint64 = 5
	actorStateDeleting    uint64 = 6
	actorStateReverting   uint64 = 7
)

func actorStateString(v uint64) string {
	switch v {
	case actorStateUnspecified:
		return "UNSPECIFIED"
	case actorStateResuming:
		return "RESUMING"
	case actorStateRunning:
		return "RUNNING"
	case actorStateSuspending:
		return "SUSPENDING"
	case actorStateSuspended:
		return "SUSPENDED"
	case actorStateCrashed:
		return "CRASHED"
	case actorStateDeleting:
		return "DELETING"
	case actorStateReverting:
		return "REVERTING"
	default:
		return fmt.Sprintf("UNKNOWN(%d)", v)
	}
}

// encodeObjectRef encodes substrate.ateapi.v1.ObjectRef { atespace = 1; name = 2 }.
func encodeObjectRef(atespace, name string) []byte {
	var b []byte
	if atespace != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, atespace)
	}
	if name != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, name)
	}
	return b
}

// encodeActorRefRequest encodes a request with a single `ObjectRef actor = 1`
// field (GetActorRequest, RevertActorRequest).
func encodeActorRefRequest(atespace, name string) []byte {
	ref := encodeObjectRef(atespace, name)
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	return protowire.AppendBytes(b, ref)
}

//	encodeSuspendActorRequest encodes SuspendActorRequest {
//	  ObjectRef actor = 1;
//	  SuspendOptions options = 2 { SuspendMode mode = 1 };
//	}.
func encodeSuspendActorRequest(atespace, name string, mode uint64) []byte {
	b := encodeActorRefRequest(atespace, name)
	var opts []byte
	opts = protowire.AppendTag(opts, 1, protowire.VarintType)
	opts = protowire.AppendVarint(opts, mode)
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	return protowire.AppendBytes(b, opts)
}

//	encodeGetActorEgressPolicyRequest encodes GetActorEgressPolicyRequest {
//	  ObjectRef actor = 1;
//	  string name = 2;
//	}.
func encodeGetActorEgressPolicyRequest(atespace, name, policyName string) []byte {
	b := encodeActorRefRequest(atespace, name)
	if policyName != "" {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendString(b, policyName)
	}
	return b
}

//	encodeListActorsRequest encodes ListActorsRequest {
//	  string atespace = 1;
//	  ListOptions options = 2 { int32 page_size = 1; string page_token = 2; };
//	}.
func encodeListActorsRequest(atespace string, pageSize int32, pageToken string) []byte {
	var b []byte
	if atespace != "" {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, atespace)
	}
	var opts []byte
	if pageSize > 0 {
		opts = protowire.AppendTag(opts, 1, protowire.VarintType)
		opts = protowire.AppendVarint(opts, uint64(pageSize))
	}
	if pageToken != "" {
		opts = protowire.AppendTag(opts, 2, protowire.BytesType)
		opts = protowire.AppendString(opts, pageToken)
	}
	if len(opts) > 0 {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendBytes(b, opts)
	}
	return b
}

//	decodeListActorsResponse decodes ListActorsResponse {
//	  repeated Actor actors = 1;
//	  string next_page_token = 2;
//	}.
func decodeListActorsResponse(b []byte, defaultAtespace string) ([]protocol.ActorInfo, string, error) {
	var actors []protocol.ActorInfo
	var nextPageToken string
	err := walk(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if typ != protowire.BytesType {
			return nil
		}
		switch num {
		case 1:
			info, err := decodeActor(v)
			if err != nil {
				return err
			}
			if info.Atespace == "" {
				info.Atespace = defaultAtespace
			}
			actors = append(actors, *info)
		case 2:
			nextPageToken = string(v)
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return actors, nextPageToken, nil
}

// decodeWrappedActor decodes a response message with `Actor actor = 1`
// (SuspendActorResponse, RevertActorResponse).
func decodeWrappedActor(b []byte) (*protocol.ActorInfo, error) {
	actorBytes, err := firstBytesField(b, 1)
	if err != nil {
		return nil, err
	}
	return decodeActor(actorBytes)
}

// decodeActor decodes substrate.ateapi.v1.Actor into protocol.ActorInfo:
//
//	ResourceMetadata metadata = 1 { atespace = 1; name = 2; uid = 3; version = 4 }
//	ObjectRef actor_template = 2
//	ActorStatus status = 5 {
//	  ActorState state = 1;
//	  WorkerAssignment worker_assignment = 2 {
//	    worker_namespace = 1; worker_pool = 2; worker_pod = 3; node_name = 7;
//	  };
//	  ActorCrash crash = 4 { message = 1 };
//	  string assigned_node = 5;
//	  repeated ActorSnapshot snapshots = 6;
//	}
func decodeActor(b []byte) (*protocol.ActorInfo, error) {
	info := &protocol.ActorInfo{
		State:     actorStateString(actorStateUnspecified),
		Available: true,
	}
	var assignedNode string
	var workerNode string

	err := walk(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if typ != protowire.BytesType {
			return nil
		}
		switch num {
		case 1: // metadata
			return walk(v, func(fn protowire.Number, ft protowire.Type, fv []byte, _ uint64) error {
				if ft != protowire.BytesType {
					return nil
				}
				switch fn {
				case 1:
					info.Atespace = string(fv)
				case 2:
					info.Name = string(fv)
				}
				return nil
			})
		case 5: // status
			return walk(v, func(fn protowire.Number, ft protowire.Type, fv []byte, n uint64) error {
				switch {
				case fn == 1 && ft == protowire.VarintType:
					info.State = actorStateString(n)
				case fn == 2 && ft == protowire.BytesType: // worker_assignment
					return walk(fv, func(wn protowire.Number, wt protowire.Type, wv []byte, _ uint64) error {
						if wt != protowire.BytesType {
							return nil
						}
						switch wn {
						case 2:
							info.WorkerPool = string(wv)
						case 3:
							info.WorkerPod = string(wv)
						case 7:
							workerNode = string(wv)
						}
						return nil
					})
				case fn == 4 && ft == protowire.BytesType: // crash
					return walk(fv, func(cn protowire.Number, ct protowire.Type, cv []byte, _ uint64) error {
						if cn == 1 && ct == protowire.BytesType {
							info.CrashMessage = string(cv)
						}
						return nil
					})
				case fn == 5 && ft == protowire.BytesType: // assigned_node
					assignedNode = string(fv)
				case fn == 6 && ft == protowire.BytesType: // repeated snapshots
					info.SnapshotCount++
				}
				return nil
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if assignedNode != "" {
		info.AssignedNode = assignedNode
	} else {
		info.AssignedNode = workerNode
	}
	return info, nil
}

// decodeEgressPolicy decodes substrate.ateapi.v1.EgressPolicy:
//
//	ResourceMetadata metadata = 1 { atespace = 1; name = 2; ... }
//	repeated EgressRule rules = 2 {
//	  oneof rule {
//	    HttpRule http = 1;
//	    HttpsRule https = 2;
//	    TlsPassthroughRule tls_passthrough = 3;
//	  }
//	}
func decodeEgressPolicy(b []byte) (*protocol.EgressPolicyInfo, error) {
	info := &protocol.EgressPolicyInfo{
		Available: true,
	}
	err := walk(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if typ != protowire.BytesType {
			return nil
		}
		switch num {
		case 1: // metadata
			return walk(v, func(fn protowire.Number, ft protowire.Type, fv []byte, _ uint64) error {
				if fn == 2 && ft == protowire.BytesType {
					info.Name = string(fv)
				}
				return nil
			})
		case 2: // repeated rules
			rule, ok, err := decodeEgressRule(v)
			if err != nil {
				return err
			}
			if ok {
				info.Rules = append(info.Rules, rule)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if info.Name == "" {
		info.Name = DefaultEgressPolicyName
	}
	return info, nil
}

func decodeEgressRule(b []byte) (protocol.EgressRuleInfo, bool, error) {
	var rule protocol.EgressRuleInfo
	var matched bool
	err := walk(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if typ != protowire.BytesType {
			return nil
		}
		var protoName string
		switch num {
		case 1:
			protoName = "http"
		case 2:
			protoName = "https"
		case 3:
			protoName = "tls_passthrough"
		default:
			return nil
		}
		matched = true
		rule = protocol.EgressRuleInfo{Protocol: protoName}
		return decodeProtocolRule(v, &rule)
	})
	return rule, matched, err
}

// decodeProtocolRule decodes HttpRule, HttpsRule, or TlsPassthroughRule:
//
//	repeated string hostnames = 1;
//	Ports ports = 2 { repeated int32 ports = 1; bool all = 2; }
//	Effects effects = 3;
func decodeProtocolRule(b []byte, rule *protocol.EgressRuleInfo) error {
	return walk(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if typ != protowire.BytesType {
			return nil
		}
		switch num {
		case 1: // repeated string hostnames
			rule.Hostnames = append(rule.Hostnames, string(v))
		case 2: // Ports
			return decodePorts(v, rule)
		case 3: // Effects (presence indicates active effects)
			rule.HasEffects = true
		}
		return nil
	})
}

func decodePorts(b []byte, rule *protocol.EgressRuleInfo) error {
	return walk(b, func(num protowire.Number, typ protowire.Type, v []byte, n uint64) error {
		switch {
		case num == 1 && typ == protowire.VarintType:
			// Unpacked repeated int32 ports = 1.
			rule.Ports = append(rule.Ports, int32(n))
		case num == 1 && typ == protowire.BytesType:
			// Packed repeated int32 ports = 1.
			rem := v
			for len(rem) > 0 {
				p, m := protowire.ConsumeVarint(rem)
				if m < 0 {
					return protowire.ParseError(m)
				}
				rule.Ports = append(rule.Ports, int32(p))
				rem = rem[m:]
			}
		case num == 2 && typ == protowire.VarintType:
			rule.AllPorts = n != 0
		}
		return nil
	})
}

func firstBytesField(b []byte, want protowire.Number) ([]byte, error) {
	var out []byte
	err := walk(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) error {
		if num == want && typ == protowire.BytesType {
			out = v
		}
		return nil
	})
	return out, err
}

func walk(b []byte, fn func(protowire.Number, protowire.Type, []byte, uint64) error) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch typ {
		case protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			if err := fn(num, typ, nil, v); err != nil {
				return err
			}
			b = b[m:]
		case protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			if err := fn(num, typ, v, 0); err != nil {
				return err
			}
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return protowire.ParseError(m)
			}
			b = b[m:]
		}
	}
	return nil
}

// rawMessage holds pre-encoded protobuf wire bytes.
type rawMessage []byte

// rawCodec passes rawMessage bytes through unchanged. It is named "proto" so
// gRPC negotiates content-type application/grpc+proto.
type rawCodec struct{}

func (rawCodec) Marshal(v any) (mem.BufferSlice, error) {
	m, ok := v.(*rawMessage)
	if !ok {
		return nil, fmt.Errorf("rawCodec: unexpected %T", v)
	}
	return mem.BufferSlice{mem.SliceBuffer(append([]byte(nil), *m...))}, nil
}

func (rawCodec) Unmarshal(data mem.BufferSlice, v any) error {
	m, ok := v.(*rawMessage)
	if !ok {
		return fmt.Errorf("rawCodec: unexpected %T", v)
	}
	*m = data.Materialize()
	return nil
}

func (rawCodec) Name() string { return "proto" }

// RawCodec returns the pass-through protobuf codec, primarily for test servers.
func RawCodec() encoding.CodecV2 { return rawCodec{} }

// RawMessage aliases rawMessage for test server handlers.
type RawMessage = rawMessage
