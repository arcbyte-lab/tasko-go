package main

// v2-A36: the Drive store, against a Drive that lives in this file. No
// Google account is needed.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/api/option"
)

type fakeNode struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	MimeType string   `json:"mimeType"`
	Parents  []string `json:"parents"`
	Trashed  bool     `json:"trashed"`
	body     []byte
}

// fakeDrive answers the five calls drive.go makes, from memory.
type fakeDrive struct {
	mu    sync.Mutex
	nodes []*fakeNode
	fail  int      // the status every call answers, when not 0
	bad   []string // what was wrong with a request
	calls int
	// onUpload runs when a file arrives, before it is answered.
	onUpload func()
	// full: how many files it takes before it refuses the rest, when not 0.
	full, taken int
}

var fakeQuery = regexp.MustCompile(`^name = '([^']*)' and '([^']*)' in parents and mimeType = '([^']*)' and trashed = false$`)

func (f *fakeDrive) find(id string) *fakeNode {
	for _, n := range f.nodes {
		if n.ID == id {
			return n
		}
	}
	return nil
}

// trashed: a file in a trashed folder goes with it. Drive itself only says so
// some seconds later, so the answers below give a node's own flag, as the real
// one did on 2026-12-14.
func (f *fakeDrive) trashed(n *fakeNode) bool {
	for ; n != nil; n = f.find(n.Parents[0]) {
		if n.Trashed {
			return true
		}
	}
	return false
}

// path is where a node is, from the root.
func (f *fakeDrive) path(id string) string {
	n := f.find(id)
	if n == nil || n.ID == "root" {
		return ""
	}
	return strings.TrimPrefix(f.path(n.Parents[0])+"/"+n.Name, "/")
}

func (f *fakeDrive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.fail != 0 {
		http.Error(w, "down", f.fail)
		return
	}
	if r.URL.Query().Get("supportsAllDrives") != "true" {
		f.bad = append(f.bad, r.Method+" "+r.URL.Path+" without supportsAllDrives")
	}
	if strings.Contains(r.URL.Path, "permissions") {
		f.bad = append(f.bad, "a file was shared")
	}
	send := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	switch {
	case r.Method == "GET" && id == "files":
		q := fakeQuery.FindStringSubmatch(r.URL.Query().Get("q"))
		if q == nil {
			f.bad = append(f.bad, "query "+r.URL.Query().Get("q"))
			return
		}
		found := []*fakeNode{}
		for _, n := range f.nodes {
			if n.Name == q[1] && n.Parents[0] == q[2] && n.MimeType == q[3] && !n.Trashed {
				found = append(found, n)
			}
		}
		send(map[string]any{"files": found})
	case r.Method == "POST":
		n := &fakeNode{ID: fmt.Sprintf("id-%d", len(f.nodes)+1)}
		if _, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); params["boundary"] != "" {
			parts := multipart.NewReader(r.Body, params["boundary"])
			meta, _ := parts.NextPart()
			json.NewDecoder(meta).Decode(n)
			media, _ := parts.NextPart()
			n.MimeType = media.Header.Get("Content-Type")
			n.body, _ = io.ReadAll(media)
			if f.onUpload != nil {
				f.onUpload()
			}
			if f.taken++; f.full != 0 && f.taken > f.full {
				http.Error(w, "full", 403)
				return
			}
		} else {
			json.NewDecoder(r.Body).Decode(n)
		}
		if f.find(n.Parents[0]) == nil {
			http.Error(w, `{"error":{"code":404}}`, 404)
			return
		}
		f.nodes = append(f.nodes, n)
		send(n)
	case f.find(id) == nil:
		http.Error(w, `{"error":{"code":404}}`, 404)
	case r.Method == "PATCH":
		json.NewDecoder(r.Body).Decode(f.find(id))
		send(f.find(id))
	case r.URL.Query().Get("alt") == "media":
		w.Write(f.find(id).body)
	case r.Method == "GET":
		send(f.find(id))
	default:
		f.bad = append(f.bad, r.Method+" "+r.URL.String())
	}
}

// withDrive gives the test server a Drive for one test.
func withDrive(t *testing.T) *fakeDrive {
	t.Helper()
	f := &fakeDrive{nodes: []*fakeNode{{ID: "root", MimeType: driveFolder, Parents: []string{""}}}}
	ts := httptest.NewServer(f)
	store, err := newDriveStore("unused.json", "root", option.WithEndpoint(ts.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	testServer.drive = store
	t.Cleanup(func() {
		testServer.drive = nil
		ts.Close()
		os.RemoveAll(filepath.Join(testMediaDir, "Tasko App"))
		if len(f.bad) > 0 {
			t.Errorf("bad requests: %v", f.bad)
		}
	})
	return f
}

const sampleKey = "Tasko App/projects/tasko-web/tasks/tw-0041/proofs/abc.pdf"

func onDisk(key string) bool {
	_, err := os.Stat(testServer.mediaPath(key))
	return err == nil
}

func TestDriveSettingsGoTogether(t *testing.T) {
	if d, err := newDriveStore("", ""); d != nil || err != nil {
		t.Errorf("neither = %v %v", d, err)
	}
	badFile := filepath.Join(t.TempDir(), "key.json")
	os.WriteFile(badFile, []byte("not a key"), 0o600)
	for _, tc := range [][2]string{{"key.json", ""}, {"", "folder"}, {filepath.Join(t.TempDir(), "none.json"), "folder"}, {badFile, "folder"}} {
		if d, err := newDriveStore(tc[0], tc[1]); err == nil {
			t.Errorf("%v = %v, no error", tc, d)
		}
	}
}

func TestStartChecksTheKeyAndTheDriveFolder(t *testing.T) {
	if err := (&server{}).checkStart(); err == nil {
		t.Error("no MEDIA_URL_KEY: no error")
	}
	if err := testServer.checkStart(); err != nil {
		t.Errorf("without Drive = %v", err)
	}
	f := withDrive(t)
	if err := testServer.checkStart(); err != nil {
		t.Errorf("good folder = %v", err)
	}
	f.find("root").Trashed = true
	if err := testServer.checkStart(); !errors.Is(err, errRootGone) {
		t.Errorf("trashed folder = %v", err)
	}
	testServer.drive.root = "wrong"
	if err := testServer.checkStart(); !errors.Is(err, errRootGone) {
		t.Errorf("wrong folder = %v", err)
	}
	f.fail = 500
	if err := testServer.checkStart(); err != nil {
		t.Errorf("Drive down = %v, must still start", err)
	}
}

func TestDriveSavesOpensAndRemoves(t *testing.T) {
	f := withDrive(t)
	body := []byte("%PDF-1.4 sample")
	id, err := testServer.saveFile(sampleKey, body)
	if err != nil || id == nil {
		t.Fatalf("save = %v %v", id, err)
	}
	if n := f.find(*id); f.path(*id) != sampleKey || n.MimeType != "application/pdf" || !bytes.Equal(n.body, body) {
		t.Errorf("in Drive: %s %s %q", f.path(*id), n.MimeType, n.body)
	}
	// On disk it is served without asking Drive.
	calls := f.calls
	if err := testServer.cacheFile(sampleKey, id); err != nil || f.calls != calls {
		t.Errorf("cached = %v, %d calls", err, f.calls-calls)
	}
	os.RemoveAll(filepath.Join(testMediaDir, "Tasko App"))
	if err := testServer.cacheFile(sampleKey, id); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(testServer.mediaPath(sampleKey)); !bytes.Equal(got, body) {
		t.Errorf("fetched = %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(testServer.mediaPath(sampleKey)), ".part-*")); len(left) != 0 {
		t.Errorf("left = %v", left)
	}
	testServer.removeFile(sampleKey, id)
	if onDisk(sampleKey) || !f.find(*id).Trashed {
		t.Error("not removed")
	}
}

func TestDriveWithoutItFilesAreOnDiskOnly(t *testing.T) {
	t.Cleanup(func() { os.RemoveAll(filepath.Join(testMediaDir, "Tasko App")) })
	id, err := testServer.saveFile(sampleKey, []byte("x"))
	if id != nil || err != nil || !onDisk(sampleKey) {
		t.Fatalf("= %v %v", id, err)
	}
	testServer.removeFile(sampleKey, nil)
	if err := testServer.cacheFile(sampleKey, nil); onDisk(sampleKey) || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("removed = %v", err)
	}
}

func TestDriveAFailedUploadKeepsNothing(t *testing.T) {
	f := withDrive(t)
	f.fail = 403
	if id, err := testServer.saveFile(sampleKey, []byte("x")); id != nil || statusOf(err) != 503 {
		t.Errorf("= %v %v", id, err)
	}
	if onDisk(sampleKey) {
		t.Error("the file is still on disk")
	}
}

func TestDriveUploadsAtOnceShareTheirFolders(t *testing.T) {
	f := withDrive(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if _, err := testServer.saveFile(fmt.Sprintf("Tasko App/projects/p/tasks/t/proofs/%d.txt", i), []byte("x")); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	folders := 0
	for _, n := range f.nodes {
		if n.MimeType == driveFolder {
			folders++
		}
	}
	if folders != 7 || len(f.nodes) != 15 { // the root too
		t.Errorf("%d folders, %d nodes", folders, len(f.nodes))
	}
}

// Someone tidies up in Drive while the server remembers the folders.
func TestDriveAFolderRemovedByHandIsMadeAgain(t *testing.T) {
	for _, folder := range []string{"proofs", "tasko-web", "Tasko App"} {
		for _, gone := range []string{"trashed", "deleted"} {
			f := withDrive(t)
			if _, err := testServer.saveFile(sampleKey, []byte("x")); err != nil {
				t.Fatal(err)
			}
			for _, n := range f.nodes {
				if n.Name == folder {
					if n.Trashed = true; gone == "deleted" {
						n.ID = "gone"
					}
				}
			}
			testServer.drive.lastTime = time.Time{} // some time later
			key := strings.Replace(sampleKey, "abc", "def", 1)
			id, err := testServer.saveFile(key, []byte("y"))
			if err != nil || f.trashed(f.find(*id)) || f.path(*id) != key {
				t.Errorf("%s %s: %v %v", folder, gone, id, err)
			}
		}
	}
	// Just checked, then forgotten because another task's folder was gone: it
	// is looked up again, never taken as no folder at all.
	g := withDrive(t)
	if _, err := testServer.saveFile(sampleKey, []byte("x")); err != nil {
		t.Fatal(err)
	}
	clear(testServer.drive.folders)
	again := strings.Replace(sampleKey, "abc", "ghi", 1)
	if id, err := testServer.saveFile(again, []byte("y")); err != nil || g.path(*id) != again {
		t.Errorf("forgotten = %v %v", id, err)
	}
	// The folder in the settings is not made again: that is for the owner.
	f := withDrive(t)
	f.nodes[0].Trashed = true
	if _, err := testServer.saveFile(sampleKey, []byte("x")); statusOf(err) != 503 || len(f.nodes) != 1 {
		t.Errorf("root trashed = %v, %d nodes", err, len(f.nodes))
	}
}

// The signed link of a row whose file is only in Drive.
func TestDriveASignedLinkFetchesWhatTheDiskLost(t *testing.T) {
	resetDB(t)
	f := withDrive(t)
	mira := asUser(t, "mira")
	file := firstImage(t, mira)
	id, err := testServer.saveFile(sampleKey, []byte("%PDF-1.4 sample"))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, "UPDATE attachments SET file = ?, drive_file_id = ? WHERE CONCAT('attachment-', id) = ?", sampleKey, *id, file.ID)
	os.RemoveAll(filepath.Join(testMediaDir, "Tasko App"))

	f.fail = 403
	if s := open(t, file.URL).StatusCode; s != 503 {
		t.Errorf("Drive down = %d", s)
	}
	f.fail = 0
	if s, kind, body := openBody(t, file.URL); s != 200 || kind != "application/pdf" || string(body) != "%PDF-1.4 sample" {
		t.Errorf("= %d %s %q", s, kind, body)
	}
	os.RemoveAll(filepath.Join(testMediaDir, "Tasko App"))
	mustExec(t, "UPDATE attachments SET drive_file_id = 'nowhere' WHERE CONCAT('attachment-', id) = ?", file.ID)
	if s := open(t, file.URL).StatusCode; s != 404 {
		t.Errorf("not in Drive = %d", s)
	}
}

func TestDriveKeysFollowTheTasksPlace(t *testing.T) {
	resetDB(t)
	key := func(id int64, place, ext string) string {
		task, err := readTeamTask(testDB, id)
		if err != nil || task == nil {
			t.Fatalf("task %d: %v", id, err)
		}
		k, err := fileKey(testDB, task, place, ext)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	for _, tc := range []struct{ key, want string }{
		{key(5, "proofs", ".jpg"), `^Tasko App/projects/tasko-web/tasks/tw-0041/proofs/[a-z2-7]{26}\.jpg$`},
		{key(23, "discussion", ""), `^Tasko App/divisions/[a-z0-9-]+/tasks/tech-0001/discussion/[a-z2-7]{26}$`},
	} {
		if !regexp.MustCompile(tc.want).MatchString(tc.key) {
			t.Errorf("%s is not %s", tc.key, tc.want)
		}
	}
	mustExec(t, "UPDATE projects SET name = ? WHERE id = 2", strings.Repeat("Long name ", 25))
	if k := key(5, "discussion", ".abcdefghi"); len(k) > 255 || !filepath.IsLocal(filepath.FromSlash(k)) {
		t.Errorf("%d: %s", len(k), k)
	}
	for name, want := range map[string]string{
		"Calendar View": "calendar-view", "../../etc": "etc", "It's 100%": "it-s-100", "計画": "project-7", "": "project-7",
	} {
		if got := slugOf(name, "project-7"); got != want {
			t.Errorf("slugOf(%q) = %q", name, got)
		}
	}
}
