package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	// downloadHeaderTimeout keeps an unresponsive server failing as fast as an API call does.
	downloadHeaderTimeout = 30 * time.Second
	// downloadTotalTimeout covers the whole body. It is long enough for a 300 MB zip on a
	// slow line, and still stops a stalled transfer from hanging the weekly run.
	downloadTotalTimeout = 30 * time.Minute
)

// attachmentExtensions are the extensions accepted from a server-supplied filename.
var attachmentExtensions = map[string]bool{
	".pdf": true, ".zip": true, ".mp3": true, ".wav": true, ".aif": true, ".aiff": true,
	".m4a": true, ".mid": true, ".midi": true, ".mp4": true, ".mov": true, ".jpg": true,
	".jpeg": true, ".png": true, ".txt": true, ".csv": true, ".pgn": true, ".epub": true,
	".doc": true, ".docx": true, ".xls": true, ".xlsx": true, ".ppt": true, ".pptx": true,
}

// newDownloadClient returns a client for large files. It shares the API client's cookies.
func newDownloadClient(jar http.CookieJar) *http.Client {
	return &http.Client{
		Jar:     jar,
		Timeout: downloadTotalTimeout,
		Transport: &http.Transport{
			TLSClientConfig:       &tls.Config{},
			DialContext:           (&net.Dialer{Timeout: downloadHeaderTimeout}).DialContext,
			TLSHandshakeTimeout:   downloadHeaderTimeout,
			ResponseHeaderTimeout: downloadHeaderTimeout,
		},
	}
}

// downloadAttachment saves the response to req as outputDir/<title><ext>, unless a complete
// copy is already there. force downloads it regardless.
func downloadAttachment(client *http.Client, req *http.Request, outputDir string, title string, force bool) error {
	// Without this, Go negotiates gzip and hides Content-Length.
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := doWithRetry(client, req, 3)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("failed to download attachment %q: status=%d", title, resp.StatusCode)
	}

	body := bufio.NewReader(resp.Body)
	head, err := body.Peek(512)
	if err != nil && err != io.EOF {
		return fmt.Errorf("failed to download attachment %q: %w", title, err)
	}
	base := path.Join(outputDir, sanitizeFilename(title))
	target := base + attachmentExtension(head, resp.Header.Get("Content-Disposition"))

	if !force {
		// Earlier versions saved every attachment as .pdf. A complete one stays where it is.
		for _, existing := range []string{target, base + ".pdf"} {
			if attachmentComplete(existing, resp.ContentLength) {
				fmt.Printf("Skipping %s (already exists)\n", path.Base(existing))
				return nil
			}
		}
	}

	fmt.Printf("Downloading: %s\n", title)
	return saveFile(target, body, resp.ContentLength)
}

// attachmentExtension picks the extension from the content, then from the server's filename.
// Anything unrecognized keeps .pdf, the name earlier versions gave every attachment.
func attachmentExtension(head []byte, contentDisposition string) string {
	contentType := http.DetectContentType(head)
	if contentType == "application/pdf" {
		return ".pdf"
	}
	if _, params, err := mime.ParseMediaType(contentDisposition); err == nil {
		if ext := strings.ToLower(path.Ext(params["filename"])); attachmentExtensions[ext] {
			return ext
		}
	}
	switch contentType {
	case "application/zip":
		return ".zip"
	case "audio/mpeg":
		return ".mp3"
	case "audio/wave":
		return ".wav"
	}
	return ".pdf"
}

// attachmentComplete reports whether file is a finished download. expectedSize is the
// server's Content-Length, or negative when the server did not send one.
func attachmentComplete(file string, expectedSize int64) bool {
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}
	if expectedSize >= 0 {
		return info.Size() == expectedSize
	}
	return validContent(file, info.Size())
}

// validContent checks the end of the file, where PDF and zip keep the marker that a
// truncated download loses. Other formats have no such marker and are accepted.
func validContent(file string, size int64) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()

	head := make([]byte, min(int(size), 512))
	if _, err := io.ReadFull(f, head); err != nil {
		return false
	}
	switch http.DetectContentType(head) {
	case "application/pdf":
		tail := make([]byte, min(int(size), 1024))
		if _, err := f.ReadAt(tail, size-int64(len(tail))); err != nil && err != io.EOF {
			return false
		}
		return bytes.Contains(tail, []byte("%%EOF"))
	case "application/zip":
		_, err := zip.NewReader(f, size)
		return err == nil
	}
	return true
}

// saveFile writes body to a temporary file beside target and renames it into place once it
// is complete, so a failed download leaves any existing target untouched. expectedSize is
// negative when unknown.
func saveFile(target string, body io.Reader, expectedSize int64) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(target), ".masterclass-dl-*.part")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()

	written, err := io.Copy(tmp, body)
	if err != nil {
		return err
	}
	if expectedSize >= 0 && written != expectedSize {
		return fmt.Errorf("incomplete download of %s: got %d of %d bytes", path.Base(target), written, expectedSize)
	}
	// CreateTemp uses 0600, which would hide the file from the media server.
	if err = tmp.Chmod(0644); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}
