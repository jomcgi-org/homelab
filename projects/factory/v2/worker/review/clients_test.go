package review_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// A base.bundle has the whole tree of the repository. A reader that cuts it
// gives a bundle that Git cannot unpack, so no patch of a coder gets through.
func TestGetBlobReadsTheWholeBlob(t *testing.T) {
	const largest = 64 << 20
	for name, tc := range map[string]struct {
		size    int
		wantErr string
	}{
		"small":            {size: 10},
		"a base.bundle":    {size: 16 << 20},
		"the largest":      {size: largest},
		"over the largest": {size: largest + 1, wantErr: "larger than 67108864 bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			blob := bytes.Repeat([]byte("0123456789abcdef"), tc.size/16+1)[:tc.size]
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(blob)
			}))
			defer srv.Close()

			store := &review.HTTPArtifactsStore{BaseURL: srv.URL, HTTPClient: srv.Client()}
			got, err := store.GetBlob(context.Background(), "t1", "base.bundle")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("GetBlob = %d bytes, %v; want an error with %q", len(got), err, tc.wantErr)
				}
				return
			}
			if err != nil || !bytes.Equal(got, blob) {
				t.Fatalf("GetBlob = %d of %d bytes, %v", len(got), len(blob), err)
			}
		})
	}
}
