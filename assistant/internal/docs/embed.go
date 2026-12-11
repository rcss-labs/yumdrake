package docs

import (
	"embed"
	"fmt"
	"io/fs"
)

//go:embed all:content
var contentFS embed.FS

// Embedded loads the guides copied into content/ at build time.
func Embedded() (*Index, error) {
	content, err := fs.Sub(contentFS, "content")
	if err != nil {
		return nil, fmt.Errorf("embedded docs: %w", err)
	}
	return Load(content)
}
