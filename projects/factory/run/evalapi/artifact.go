package evalapi

const (
	// MaxArtifacts bounds the pictures that one script emits.
	MaxArtifacts = 4
	// MaxArtifactBytes bounds the sources of one run together. The child refuses to
	// print more than 64 KiB in all, so this leaves room for 16 KiB of output and the
	// frames. It is also under the 64 KiB that the renderer takes for one source.
	MaxArtifactBytes = 48_000
)

// Artifact is the source of a picture that a script gave to emit(kind, source).
// The kind is figure, svg, mermaid, vega-lite, table, html or gif.
type Artifact struct {
	Kind   string `json:"kind"`
	Source string `json:"source"`
}
