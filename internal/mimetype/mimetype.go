// Package mimetype names the Content-Type of a file by its extension, from a
// small built-in table, so the same answer is given wherever Yumdrake uploads
// files to S3 (s3-action put, s3-publish). It does not read the operating
// system's mime database: the result must not depend on the machine.
package mimetype

import (
	"path"
	"strings"
)

// Default is the type of a file whose extension is not in the table.
const Default = "application/octet-stream"

var byExtension = map[string]string{
	".html":        "text/html; charset=utf-8",
	".htm":         "text/html; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".json":        "application/json",
	".map":         "application/json",
	".webmanifest": "application/manifest+json",
	".xml":         "application/xml",
	".txt":         "text/plain; charset=utf-8",
	".md":          "text/markdown; charset=utf-8",
	".csv":         "text/csv; charset=utf-8",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".webp":        "image/webp",
	".avif":        "image/avif",
	".ico":         "image/x-icon",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".ttf":         "font/ttf",
	".otf":         "font/otf",
	".pdf":         "application/pdf",
	".zip":         "application/zip",
	".gz":          "application/gzip",
	".tgz":         "application/gzip",
	".wasm":        "application/wasm",
	".mp3":         "audio/mpeg",
	".mp4":         "video/mp4",
	".webm":        "video/webm",
}

// ForFile returns the Content-Type for a file name or key, by its extension
// (case-insensitive), or Default.
func ForFile(name string) string {
	if contentType, ok := byExtension[strings.ToLower(path.Ext(name))]; ok {
		return contentType
	}
	return Default
}
