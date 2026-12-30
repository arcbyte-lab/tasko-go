package main

// v2-A38: comments with files.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
)

type sentFile struct {
	name string
	body []byte
}

// formRequest is a comment's form, as the app sends it.
func formRequest(t *testing.T, token, path, text string, files ...sentFile) *http.Request {
	t.Helper()
	return formRequestAs(t, "files", token, path, text, files...)
}

// formRequestAs sends the files under another part name, as "files[]".
func formRequestAs(t *testing.T, field, token, path, text string, files ...sentFile) *http.Request {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if text != "" {
		w.WriteField("body", text)
	}
	for _, f := range files {
		part, err := w.CreateFormFile(field, f.name)
		if err != nil {
			t.Fatal(err)
		}
		part.Write(f.body)
	}
	w.Close()
	req := httptest.NewRequest("POST", path, &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func sendForm(t *testing.T, token, path, text string, files ...sentFile) (int, string) {
	t.Helper()
	res, err := testApp.Test(formRequest(t, token, path, text, files...), fiber.TestConfig{Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

func clearUploads(t *testing.T) {
	t.Cleanup(func() { os.RemoveAll(filepath.Join(testMediaDir, "Tasko App")) })
}

func counts(t *testing.T) [3]int {
	t.Helper()
	return [3]int{
		one[int](t, "SELECT COUNT(*) FROM comments"), one[int](t, "SELECT COUNT(*) FROM attachments"),
		one[int](t, "SELECT COUNT(*) FROM activity_logs"),
	}
}

func fileNames(files []mediaFile) []string {
	return names(files, func(f mediaFile) string { return f.Type + " " + f.Name })
}

func TestCommentWithTextAndFiles(t *testing.T) {
	resetDB(t)
	f := withDrive(t)
	mira := asUser(t, "mira")
	s, raw := sendForm(t, mira, "/tasks/5/comments", " Five screens ",
		sentFile{"calendar view.png", pngOf(t, twoHalves(60, 40, red, blue))}, sentFile{`C:\docs\notes.PDF`, []byte("%PDF-1.4")}, sentFile{"data.zip", []byte("PK")})
	if s != 201 {
		t.Fatalf("= %d %s", s, raw)
	}
	got := decode[commentOut](t, raw)
	if got.Body != "Five screens" || got.Author.ID != 1 || !slices.Equal(fileNames(got.Files), []string{"image calendar view", "document notes.PDF", "document data.zip"}) {
		t.Errorf("= %s", raw)
	}
	image, pdf := got.Files[0], got.Files[1]
	if *image.Mime != "image/jpeg" || *image.Width != 60 || *image.Height != 40 || image.Uploader != (idName{1, "Mira"}) || image.UploadedAt == nil {
		t.Errorf("image = %+v", image)
	}
	if *pdf.Mime != "application/pdf" || *pdf.Size != 8 || pdf.Width != nil {
		t.Errorf("pdf = %+v", pdf)
	}
	// In its Drive folder, and its link works once the disk has lost it.
	id := one[string](t, "SELECT drive_file_id FROM attachments WHERE original_name = 'calendar view'")
	if !strings.HasPrefix(f.path(id), "Tasko App/projects/tasko-web/tasks/tw-0041/discussion/") {
		t.Errorf("in Drive at %s", f.path(id))
	}
	os.RemoveAll(filepath.Join(testMediaDir, "Tasko App"))
	if s, kind, body := openBody(t, image.URL); s != 200 || kind != "image/jpeg" || decoded(t, body).Bounds().Dx() != 60 {
		t.Errorf("open = %d %s", s, kind)
	}
	// The detail, Media, the Discussion list and the log have them too.
	comments := detailOf(t, mira, "/tasks/5").Comments
	if last := comments[len(comments)-1]; last.Body != "Five screens" || !slices.Equal(fileNames(last.Files), fileNames(got.Files)) {
		t.Errorf("detail = %+v", last)
	}
	media := fileNames(getJSON[taskFilesJSON](t, mira, "/media/tasks/5/files").Files)
	for _, want := range fileNames(got.Files) {
		if !slices.Contains(media, want) {
			t.Errorf("Media has %v, not %s", media, want)
		}
	}
	for _, d := range getJSON[struct{ Discussions []discussion }](t, mira, "/discussions").Discussions {
		if d.TaskID == 5 && (d.LastFiles != 3 || d.Last.Body != "Five screens") {
			t.Errorf("discussion = %+v", d)
		}
	}
	if got := lastLogChanges(t, 5); !strings.Contains(got, `"files":3`) || !strings.Contains(got, `"body":"Five screens"`) {
		t.Errorf("log = %s", got)
	}
}

// v2-A54: tasko-app's PHP needs "files[]", so the app sends that; both names work.
func TestCommentTakesFilesAndFilesBrackets(t *testing.T) {
	resetDB(t)
	withDrive(t)
	mira := asUser(t, "mira")
	for _, c := range []struct {
		field string
		files []sentFile
	}{
		{"files[]", []sentFile{{"a.pdf", []byte("%PDF-1.4")}, {"b.zip", []byte("PK")}}},
		{"files", []sentFile{{"c.pdf", []byte("%PDF-1.4")}}},
	} {
		res, err := testApp.Test(formRequestAs(t, c.field, mira, "/tasks/5/comments", "", c.files...), fiber.TestConfig{Timeout: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		want := names(c.files, func(f sentFile) string { return "document " + f.name })
		if res.StatusCode != 201 || !slices.Equal(fileNames(decode[commentOut](t, string(raw)).Files), want) {
			t.Errorf("%s: = %d %s, want %v", c.field, res.StatusCode, raw, want)
		}
	}
}

func TestCommentWithOnlyTextOrOnlyFiles(t *testing.T) {
	resetDB(t)
	clearUploads(t)
	mira := asUser(t, "mira")
	// JSON answers as it did, with no files.
	s, raw := send(t, mira, "POST", "/tasks/5/comments", m{"body": "On it."})
	if s != 201 || !strings.Contains(raw, `"files":[]`) || strings.Contains(lastLogChanges(t, 5), "files") {
		t.Errorf("JSON = %d %s", s, raw)
	}
	if s, raw := sendForm(t, mira, "/tasks/5/comments", "A form"); s != 201 || !strings.Contains(raw, `"files":[]`) {
		t.Errorf("text form = %d %s", s, raw)
	}
	s, raw = sendForm(t, mira, "/tasks/5/comments", "", sentFile{"a.txt", []byte("x")})
	if got := decode[commentOut](t, raw); s != 201 || got.Body != "" || len(got.Files) != 1 {
		t.Errorf("a file only = %d %s", s, raw)
	}
	// Without Drive it is on disk only.
	if n := one[int](t, "SELECT COUNT(*) FROM attachments WHERE original_name = 'a.txt' AND drive_file_id IS NULL AND comment_id IS NOT NULL"); n != 1 {
		t.Errorf("%d rows", n)
	}
	var row discussion
	for _, d := range getJSON[struct{ Discussions []discussion }](t, mira, "/discussions").Discussions {
		if d.TaskID == 5 {
			row = d
		}
	}
	if row.Last.Body != "" || row.LastFiles != 1 {
		t.Errorf("discussion = %+v", row)
	}
}

func TestCommentRefusalsKeepNothing(t *testing.T) {
	resetDB(t)
	f := withDrive(t)
	mira, zed := asUser(t, "mira"), outsider(t)
	good := sentFile{"good.txt", []byte("x")}
	before := counts(t)
	eleven := slices.Repeat([]sentFile{good}, 11)
	for _, tc := range []struct {
		name, token string
		files       []sentFile
		status      int
		says        string
	}{
		{"nothing", mira, nil, 400, "A comment needs text or a file"},
		{"11 files", mira, eleven, 400, "A comment takes 10 files at most"},
		{"one that runs", mira, []sentFile{good, {"run.exe", []byte("MZ")}, good}, 415, "run.exe: This type of file can't be sent"},
		{"an empty one", mira, []sentFile{good, {"empty.txt", nil}}, 400, "empty.txt: The file is empty"},
		{"one over 10 MB", mira, []sentFile{good, {"big.zip", make([]byte, fileMaxBytes+1)}}, 413, "big.zip: The file must be 10 MB or less"},
		{"not a member", zed, []sentFile{good}, 403, ""},
	} {
		if s, raw := sendForm(t, tc.token, "/tasks/5/comments", "", tc.files...); s != tc.status || tc.says != "" && raw != tc.says {
			t.Errorf("%s = %d %s", tc.name, s, raw)
		}
	}
	if got := counts(t); got != before || f.taken != 0 || onDisk("Tasko App") {
		t.Errorf("rows %v, were %v; %d uploads", got, before, f.taken)
	}
}

// Drive takes two files and refuses the third.
func TestCommentADriveFailureHalfwayTakesAllBack(t *testing.T) {
	resetDB(t)
	f := withDrive(t)
	f.full = 2
	mira := asUser(t, "mira")
	before := counts(t)
	files := []sentFile{{"1.txt", []byte("1")}, {"2.txt", []byte("2")}, {"3.txt", []byte("3")}}
	if s, raw := sendForm(t, mira, "/tasks/5/comments", "Three", files...); s != 503 {
		t.Errorf("= %d %s", s, raw)
	}
	kept, trashed := 0, 0
	for _, n := range f.nodes {
		if n.body != nil {
			if kept++; n.Trashed {
				trashed++
			}
		}
	}
	if got := counts(t); got != before || kept != 2 || trashed != 2 {
		t.Errorf("rows %v, were %v; %d of %d in the trash", got, before, trashed, kept)
	}
	if left, _ := filepath.Glob(testServer.mediaPath("Tasko App/projects/tasko-web/tasks/tw-0041/discussion/*")); len(left) != 0 {
		t.Errorf("on disk: %v", left)
	}
}

// The project is cancelled while the files are on their way (0029).
func TestCommentOnATaskClosedMeanwhileTakesItsFilesBack(t *testing.T) {
	resetDB(t)
	f := withDrive(t)
	mira := asUser(t, "mira")
	before := counts(t)
	f.onUpload = func() { mustExec(t, "UPDATE projects SET status = 'cancelled' WHERE id = 2") }
	if s, raw := sendForm(t, mira, "/tasks/5/comments", "Late", sentFile{"1.txt", []byte("1")}); s != 409 {
		t.Errorf("= %d %s", s, raw)
	}
	if file := f.nodes[len(f.nodes)-1]; counts(t) != before || file.body == nil || !file.Trashed {
		t.Errorf("rows %v, were %v; %+v", counts(t), before, file)
	}
	// And from the start it is refused before any upload.
	f.onUpload, f.taken = nil, 0
	if s, _ := sendForm(t, mira, "/tasks/5/comments", "Later", sentFile{"1.txt", []byte("1")}); s != 409 || f.taken != 0 {
		t.Errorf("= %d, %d uploads", s, f.taken)
	}
}

// Ten full files fit, over a real connection; the bigger limit is for a
// comment's form and nothing else.
func TestCommentTenFullFilesFitAndOtherRoutesKeepTheirLimit(t *testing.T) {
	resetDB(t)
	clearUploads(t)
	mira := asUser(t, "mira")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	app := newApp(testServer)
	go app.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true})
	t.Cleanup(func() { app.Shutdown() })
	post := func(req *http.Request) (int, string, error) {
		req.RequestURI, req.URL.Scheme, req.URL.Host = "", "http", ln.Addr().String()
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(raw), nil
	}
	full := make([]byte, fileMaxBytes)
	ten := []sentFile{}
	for i := range 10 {
		ten = append(ten, sentFile{fmt.Sprintf("%d.zip", i), full})
	}
	s, raw, err := post(formRequest(t, mira, "/tasks/5/comments", "Ten", ten...))
	if err != nil || s != 201 || len(decode[commentOut](t, raw).Files) != 10 {
		t.Errorf("ten = %d %v %.200s", s, err, raw)
	}
	// Elsewhere 40 MB is past the limit: an error, or a connection cut off.
	for _, path := range []string{"/auth/login", "/tasks/5/proof", "/tasks/5/comments/x"} {
		if s, _, err := post(formRequest(t, mira, path, "", ten[:4]...)); err == nil && s != 413 {
			t.Errorf("%s = %d", path, s)
		}
	}
	req := formRequest(t, mira, "/tasks/5/comments", "", ten[:4]...)
	req.Header.Set("Content-Type", "application/json")
	if s, _, err := post(req); err == nil && s != 413 {
		t.Errorf("40 MB of JSON = %d", s)
	}
}

func TestCommentNamesAreCleaned(t *testing.T) {
	resetDB(t)
	clearUploads(t)
	long := strings.Repeat("é", 150) + ".txt" // the cut at 200 bytes splits a letter
	s, raw := sendForm(t, asUser(t, "mira"), "/tasks/5/comments", "bad \xff byte", sentFile{long, []byte("x")}, sentFile{"../../up.txt", []byte("x")})
	if s != 201 {
		t.Fatal(errors.New(raw))
	}
	got := decode[commentOut](t, raw).Files
	if n := got[0].Name; !strings.HasSuffix(n, "é.txt") || len(n) > 200 || got[1].Name != "up.txt" {
		t.Errorf("= %q %q", n, got[1].Name)
	}
}

// v2-A39: the seeded thread, as the API sends it.
func TestCommentVariants(t *testing.T) {
	_, out, _ := seedVariants(t)
	mira := variantUser(t, "mira")
	id := variantTask(t, out, "web-extension")
	got := names(detailOf(t, mira, fmt.Sprintf("/tasks/%d", id)).Comments, func(c commentOut) string {
		docs := 0
		for _, f := range c.Files {
			if f.Type == "document" {
				docs++
			}
		}
		return fmt.Sprintf("%s: %t %d %d", c.Author.Name, c.Body != "", len(c.Files)-docs, docs)
	})
	if want := []string{"Ana: true 1 1", "Mira: true 5 0", "Budi: true 0 1", "Mira: false 1 0"}; !slices.Equal(got, want) {
		t.Errorf("author: text, images, documents = %v", got)
	}
	found := false
	for _, d := range getJSON[struct{ Discussions []discussion }](t, mira, "/discussions").Discussions {
		if d.TaskID == id {
			found = d.Last.Body == "" && d.LastFiles == 1 && d.Last.Author.Name == "Mira" && d.Unread == 0
		}
	}
	if !found {
		t.Error("the Discussion list has no thread that ends with a file only")
	}
}
