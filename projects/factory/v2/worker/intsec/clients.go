// invariant: HOME-392-1
package intsec

import (
	"context"
	"errors"
	"net/http"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// HTTPArtifactsStore implements IntsecArtifactsStore strictly against
// factory-artifacts-intsec, enforcing GuardArtifactsURL on every operation.
type HTTPArtifactsStore struct {
	BaseURL       string
	TokenFile     string
	HTTPClient    *http.Client
	AllowLoopback bool
}

var _ IntsecArtifactsStore = (*HTTPArtifactsStore)(nil)

func (s *HTTPArtifactsStore) inner() (*review.HTTPArtifactsStore, error) {
	if err := GuardArtifactsURL(s.BaseURL, s.AllowLoopback); err != nil {
		return nil, err
	}
	return &review.HTTPArtifactsStore{
		BaseURL:    s.BaseURL,
		TokenFile:  s.TokenFile,
		HTTPClient: s.HTTPClient,
	}, nil
}

func (s *HTTPArtifactsStore) PutInput(ctx context.Context, turnID, name string, data []byte, contentType string) (string, string, error) {
	st, err := s.inner()
	if err != nil {
		return "", "", err
	}
	ref, err := st.PutInput(ctx, turnID, name, data, contentType)
	if err != nil {
		return "", "", err
	}
	if ref.S3Key == "" {
		ref.S3Key = turnID + "/inputs/" + name
	}
	return ref.S3Key, ref.SHA256, nil
}

func (s *HTTPArtifactsStore) GetBlob(ctx context.Context, turnID, name string) ([]byte, error) {
	st, err := s.inner()
	if err != nil {
		return nil, err
	}
	if turnID == "" || name == "" {
		return nil, errors.New("intsec artifacts: turnID and name are required")
	}
	return st.GetBlob(ctx, turnID, name)
}
