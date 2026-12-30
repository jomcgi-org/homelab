// Package evalapi defines the attachments Bosun sends to factory-run and the
// pictures that a script sends back.
package evalapi

// MaxImageBytes leaves room in the child's 1 MiB request for four base64
// images, the script and 64 KiB of text, including JSON escaping.
const MaxImageBytes = 64 << 10

// File holds the text available to the turn or an image's metadata and,
// for a small image, its bytes. An empty text file still has a text field.
type File struct {
	Name      string  `json:"name"`
	MediaType string  `json:"media_type"`
	Bytes     int     `json:"bytes"`
	Text      *string `json:"text,omitempty"`
	Truncated bool    `json:"truncated"`
	Width     int     `json:"width,omitempty"`
	Height    int     `json:"height,omitempty"`
	Base64    string  `json:"base64,omitempty"`
}
