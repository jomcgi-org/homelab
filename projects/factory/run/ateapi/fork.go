package ateapi

// EffectiveFork prefers the v1.1.0 fork and falls back to the v1.0.1 field
// while the control plane rolls out.
func (x *ActorStatus) EffectiveFork() *ActorFork {
	if fork := x.GetFork(); fork != nil {
		return fork
	}
	return x.GetLegacyFork()
}
