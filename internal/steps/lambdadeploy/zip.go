package lambdadeploy

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"sort"
	"time"
)

// zipTime is the modification time of every file in a package: a fixed time, so
// the same files always give the same bytes and so the same hash.
var zipTime = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// packedFile is one file of a folder, read into memory.
type packedFile struct {
	name string
	data []byte
}

// folderWalk visits the files of a folder. The workspace's own reader has
// already refused links, unsafe names and oversized folders.
type folderWalk func(visit func(name string, size int64, r io.Reader) error) error

// zipFolder makes a zip of the files walk visits. The bytes depend only on the
// names and contents: files are sorted by name, every one has the same time and
// a fixed mode (0644; "bootstrap", the entry point of a custom runtime, 0755).
func zipFolder(walk folderWalk) ([]byte, error) {
	var files []packedFile
	err := walk(func(name string, _ int64, r io.Reader) error {
		data, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		files = append(files, packedFile{name: name, data: data})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, file := range files {
		header := &zip.FileHeader{Name: file.name, Method: zip.Deflate, Modified: zipTime}
		if file.name == "bootstrap" {
			header.SetMode(0o755)
		} else {
			header.SetMode(0o644)
		}
		entry, err := writer.CreateHeader(header)
		if err != nil {
			return nil, err
		}
		if _, err := entry.Write(file.data); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// codeSHA256 is the hash of a package as Lambda reports it: the base64 of the
// SHA-256 of the zip's bytes.
func codeSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// tooLarge is the message for a package above the limit of a direct upload.
func tooLarge(size, limit int64) string {
	megabytes := (size + (1 << 20) - 1) >> 20
	return fmt.Sprintf("the package is %d MB; a package sent directly may be at most %d MB. Put it in S3 and use an s3:// from", megabytes, limit>>20)
}
