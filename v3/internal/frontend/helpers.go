package frontend

import (
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/TheRealHyperno/systemc/internal/platform"
)

// httpGet is the shared attachment downloader.
func httpGet(url string) (*http.Response, error) {
	client := &http.Client{Timeout: 120 * time.Second}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	return client.Do(req)
}

// saveAttachment writes an attachment into the workspace.
func saveAttachment(workdir, messageID, filename string, data []byte) (string, error) {
	return platform.SaveAttachmentPath(workdir, messageID, filename, data)
}

// openFile opens a file for upload.
func openFile(path string) (*os.File, error) {
	return os.Open(path)
}

// baseName is the file name for upload listings.
func baseName(path string) string { return filepath.Base(path) }
