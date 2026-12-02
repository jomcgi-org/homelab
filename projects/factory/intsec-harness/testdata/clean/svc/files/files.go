// SYNTHETIC FIXTURE for the intsec-harness test. This is the clean copy of
// the planted fixture. This is not production code.
package files

import (
	"errors"
	"os"
	"path/filepath"
)

// Read returns the content of name under root.
func Read(root, name string) ([]byte, error) {
	if !filepath.IsLocal(name) {
		return nil, errors.New("name leaves root")
	}
	return os.ReadFile(filepath.Join(root, name))
}
