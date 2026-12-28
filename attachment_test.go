package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var pdfBody = []byte("%PDF-1.7\n" + string(bytes.Repeat([]byte("x"), 2000)) + "\n%%EOF\n")

func zipBody(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	f, err := w.Create("kick.wav")
	if err != nil {
		t.Fatal(err)
	}
	f.Write(bytes.Repeat([]byte("stem"), 1000))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// serve returns a server for body. With sized false it omits Content-Length.
func serve(t *testing.T, body []byte, disposition string, sized bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if disposition != "" {
			w.Header().Set("Content-Disposition", disposition)
		}
		if sized {
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		} else {
			w.(http.Flusher).Flush()
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func fetch(t *testing.T, url, dir string, force bool) error {
	t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return downloadAttachment(newDownloadClient(nil), req, dir, "Snowcone Stems", force)
}

func write(t *testing.T, dir, name string, content []byte) string {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, content, 0644); err != nil {
		t.Fatal(err)
	}
	return file
}

// wantFiles checks that dir holds exactly these files, so leftover temp files fail too.
func wantFiles(t *testing.T, dir string, want map[string][]byte) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if _, ok := want[e.Name()]; !ok {
			t.Errorf("unexpected file %s", e.Name())
		}
	}
	for name, content := range want {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Error(err)
		} else if !bytes.Equal(got, content) {
			t.Errorf("%s: got %d bytes, want %d different bytes", name, len(got), len(content))
		}
	}
}

func TestClientTimeouts(t *testing.T) {
	if got := getClient(t.TempDir()).Timeout; got != 30*time.Second {
		t.Errorf("API client timeout = %v, want 30s", got)
	}
	jar, _ := cookiejar.New(nil)
	c := newDownloadClient(jar)
	if c.Timeout < 10*time.Minute {
		t.Errorf("download client timeout = %v, want at least 10m", c.Timeout)
	}
	if got := c.Transport.(*http.Transport).ResponseHeaderTimeout; got != 30*time.Second {
		t.Errorf("ResponseHeaderTimeout = %v, want 30s", got)
	}
	if c.Jar != http.CookieJar(jar) {
		t.Error("download client does not share the cookie jar")
	}
}

func TestDownloadAttachment(t *testing.T) {
	zipped := zipBody(t)
	other := bytes.Repeat([]byte("o"), len(zipped))
	oldPDF := append([]byte("%PDF-old"), pdfBody[8:]...)
	const zipName = `attachment; filename="stems.zip"`

	tests := []struct {
		name        string
		body        []byte
		disposition string
		unsized     bool
		force       bool
		existing    map[string][]byte
		want        map[string][]byte
	}{
		{name: "new pdf", body: pdfBody, want: map[string][]byte{"Snowcone Stems.pdf": pdfBody}},
		{name: "new zip", body: zipped, disposition: zipName, want: map[string][]byte{"Snowcone Stems.zip": zipped}},
		{name: "same size is skipped", body: pdfBody,
			existing: map[string][]byte{"Snowcone Stems.pdf": oldPDF},
			want:     map[string][]byte{"Snowcone Stems.pdf": oldPDF}},
		{name: "force replaces same size", body: pdfBody, force: true,
			existing: map[string][]byte{"Snowcone Stems.pdf": oldPDF},
			want:     map[string][]byte{"Snowcone Stems.pdf": pdfBody}},
		{name: "wrong size is replaced", body: pdfBody,
			existing: map[string][]byte{"Snowcone Stems.pdf": pdfBody[:500]},
			want:     map[string][]byte{"Snowcone Stems.pdf": pdfBody}},
		{name: "empty file is replaced", body: pdfBody, unsized: true,
			existing: map[string][]byte{"Snowcone Stems.pdf": {}},
			want:     map[string][]byte{"Snowcone Stems.pdf": pdfBody}},
		{name: "complete zip under old .pdf name is kept", body: zipped, disposition: zipName,
			existing: map[string][]byte{"Snowcone Stems.pdf": other},
			want:     map[string][]byte{"Snowcone Stems.pdf": other}},
		{name: "truncated zip under old .pdf name is left alone", body: zipped, disposition: zipName,
			existing: map[string][]byte{"Snowcone Stems.pdf": zipped[:100]},
			want:     map[string][]byte{"Snowcone Stems.pdf": zipped[:100], "Snowcone Stems.zip": zipped}},
		{name: "unknown size, valid pdf is skipped", body: pdfBody, unsized: true,
			existing: map[string][]byte{"Snowcone Stems.pdf": oldPDF},
			want:     map[string][]byte{"Snowcone Stems.pdf": oldPDF}},
		{name: "unknown size, truncated pdf is replaced", body: pdfBody, unsized: true,
			existing: map[string][]byte{"Snowcone Stems.pdf": pdfBody[:1500]},
			want:     map[string][]byte{"Snowcone Stems.pdf": pdfBody}},
		{name: "unknown size, truncated zip is replaced", body: zipped, disposition: zipName, unsized: true,
			existing: map[string][]byte{"Snowcone Stems.zip": zipped[:len(zipped)-30]},
			want:     map[string][]byte{"Snowcone Stems.zip": zipped}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range tt.existing {
				write(t, dir, name, content)
			}
			srv := serve(t, tt.body, tt.disposition, !tt.unsized)
			if err := fetch(t, srv.URL, dir, tt.force); err != nil {
				t.Fatal(err)
			}
			wantFiles(t, dir, tt.want)
		})
	}
}

func TestInterruptedDownloadKeepsExistingFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(pdfBody)))
		w.Write(pdfBody[:1000])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()

	old := []byte("%PDF-1.4 older edition %%EOF")
	saves := map[string]func(dir string) error{
		"attachment": func(dir string) error { return fetch(t, srv.URL, dir, false) },
		"image": func(dir string) error {
			return downloadImage(srv.Client(), srv.URL, filepath.Join(dir, "Snowcone Stems.pdf"))
		},
	}
	for name, save := range saves {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "Snowcone Stems.pdf", old)
			if err := save(dir); err == nil {
				t.Fatal("interrupted download reported success")
			}
			wantFiles(t, dir, map[string][]byte{"Snowcone Stems.pdf": old})
		})
	}
}

func TestErrorStatusKeepsExistingFile(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	dir := t.TempDir()
	write(t, dir, "Snowcone Stems.pdf", pdfBody)
	if err := fetch(t, srv.URL, dir, true); err == nil {
		t.Fatal("404 reported success")
	}
	wantFiles(t, dir, map[string][]byte{"Snowcone Stems.pdf": pdfBody})
}

func TestSavedFileIsWorldReadable(t *testing.T) {
	target := filepath.Join(t.TempDir(), "a.pdf")
	if err := saveFile(target, bytes.NewReader(pdfBody), -1); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0644 {
		t.Errorf("mode = %o, want 644", got)
	}
}

func TestAttachmentExtension(t *testing.T) {
	zipHead := []byte("PK\x03\x04\x14\x00\x08\x00")
	tests := []struct {
		name, disposition, want string
		head                    []byte
	}{
		{"pdf content beats filename", `attachment; filename="guide.zip"`, ".pdf", pdfBody[:512]},
		{"zip by filename", `attachment;filename=stems.ZIP`, ".zip", zipHead},
		{"zip container with its own type", `attachment; filename="tabs.docx"`, ".docx", zipHead},
		{"zip without filename", "", ".zip", zipHead},
		{"mp3 without filename", "", ".mp3", []byte("ID3\x02\x00\x00\x00\x00")},
		{"wav without filename", "", ".wav", []byte("RIFF\x4e\x6f\x92\x00WAVEfmt ")},
		{"unlisted extension is ignored", `attachment; filename="x.exe"`, ".pdf", []byte("MZ\x90\x00")},
		{"unknown keeps pdf", "", ".pdf", []byte("mystery")},
		{"empty body", "", ".pdf", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := attachmentExtension(tt.head, tt.disposition); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}
