// Package reviewsim carries simulated GitHub changes between the connector
// and reviewer test processes. Each process owns its normal service harness.
package reviewsim

type Poll struct {
	Head, Body, Approval string
	Gated, RetainBlocker bool
	Reply                []byte
}

type Check struct {
	Conclusion, Summary string
	Blocking            []string
	Capped              bool
}
