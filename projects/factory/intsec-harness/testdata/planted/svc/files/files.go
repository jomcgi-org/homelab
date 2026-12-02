// SYNTHETIC FIXTURE for the intsec-harness test. The bug below is planted on
// purpose. This is not production code.
package files

import (
	"os"
	"path/filepath"
)

// Read returns the content of name under root.
// PLANTED BUG (path traversal): name is not checked, so "../x" leaves root.
func Read(root, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(root, name))
}
