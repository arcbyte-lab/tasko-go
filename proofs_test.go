package main

// v2-A18: image and file proofs, POST /tasks/:id/proof.

import (
	"bytes"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func postProofFile(t *testing.T, token, path, name string, body []byte) (int, string) {
	t.Helper()
	req := httptest.NewRequest("POST", path+"/proof?name="+url.QueryEscape(name), bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := testApp.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func proofFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	filepath.WalkDir(filepath.Join(testMediaDir, "Tasko App"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	return files
}

func clearProofs(t *testing.T) {
	os.RemoveAll(filepath.Join(testMediaDir, "Tasko App"))
	t.Cleanup(func() { os.RemoveAll(filepath.Join(testMediaDir, "Tasko App")) })
}

func lastLogChanges(t *testing.T, taskID int64) string {
	t.Helper()
	return one[string](t, "SELECT changes FROM activity_logs WHERE subject_type = 'task' AND subject_id = ? ORDER BY id DESC LIMIT 1", taskID)
}

func TestProofAnImageUploadSendsTheTaskToReview(t *testing.T) {
	_, out, _ := seedVariants(t)
	clearProofs(t)
	id := variantTask(t, out, "web-needs-proof")
	path := fmt.Sprintf("/tasks/%d", id)
	budi := variantUser(t, "budi")
	before := len(noteRows(t))
	shot := pngOf(t, twoHalves(60, 40, red, blue))

	s, raw := postProofFile(t, budi, path, "release shot.png", shot)
	if s != 200 || decode[task](t, raw).Status != "review" {
		t.Fatalf("= %d %s", s, raw)
	}
	p := detailOf(t, budi, path).Proofs[0]
	if p.Kind != "image" || p.FileName == nil || *p.FileName != "release shot" || p.Size == nil || p.Review.State != "pending" {
		t.Errorf("proof = %+v", p)
	}
	// Kept as a JPEG (v2-A35), and the size is the kept file's.
	if status, mime, body := openBody(t, p.URL); status != 200 || mime != "image/jpeg" || int64(len(body)) != *p.Size || decoded(t, body).Bounds().Dx() != 60 {
		t.Errorf("open = %d %s %d bytes, size %d", status, mime, len(body), *p.Size)
	}
	if files := proofFiles(t); len(files) != 1 || filepath.Ext(files[0]) != ".jpg" {
		t.Errorf("files = %v", files)
	}
	if got := lastLogChanges(t, id); !strings.Contains(got, `"proofFile":"release shot"`) {
		t.Errorf("log = %s", got)
	}
	rows := noteRows(t)[before:]
	if len(rows) == 0 || rows[0].kind != "task_review_requested" {
		t.Errorf("notes = %+v", rows)
	}
}

func TestProofAFileIsKeptAsItCameAndMediaListsIt(t *testing.T) {
	_, out, _ := seedVariants(t)
	clearProofs(t)
	id := variantTask(t, out, "web-self-review")
	path := fmt.Sprintf("/tasks/%d", id)
	ana := variantUser(t, "ana")
	csv := []byte("week,signups\n49,120\n")
	if s, raw := postProofFile(t, ana, path, `C:\exports\signups.csv`, csv); s != 200 {
		t.Fatalf("= %d %s", s, raw)
	}
	p := detailOf(t, ana, path).Proofs[0]
	if p.Kind != "file" || *p.FileName != "signups.csv" || *p.Size != int64(len(csv)) {
		t.Errorf("proof = %+v", p)
	}
	// The type comes from the system's table for .csv, which differs by OS.
	if status, _, body := openBody(t, p.URL); status != 200 || !bytes.Equal(body, csv) {
		t.Errorf("open = %d %q", status, body)
	}
	files := getJSON[struct{ Files []mediaFile }](t, ana, fmt.Sprintf("/media/tasks/%d/files", id)).Files
	if len(files) == 0 || files[0].Name != "signups.csv" || files[0].Source != "proof" {
		t.Errorf("media = %+v", files)
	}
}

func TestProofRefusals(t *testing.T) {
	_, out, _ := seedVariants(t)
	clearProofs(t)
	image := fmt.Sprintf("/tasks/%d", variantTask(t, out, "web-needs-proof"))
	link := fmt.Sprintf("/tasks/%d", variantTask(t, out, "web-sub-link"))
	budi, mira := variantUser(t, "budi"), variantUser(t, "mira")
	file := fmt.Sprintf("/tasks/%d", variantTask(t, out, "web-self-review"))
	ana := variantUser(t, "ana")
	big := append(append([]byte{}, pngBytes...), make([]byte, fileMaxBytes)...)
	for _, tc := range []struct {
		name, token, path string
		body              []byte
		status            int
	}{
		{"over 10 MB", budi, image, big, 413},
		{"text to an Image task", budi, image, []byte("not an image"), 415},
		{"a broken image", budi, image, pngBytes, 415},
		{"an image to a File task", ana, file, pngOf(t, twoHalves(4, 4, red, blue)), 415},
		{"empty", budi, image, nil, 400},
		{"an upload to a Link task", budi, link, pngBytes, 422},
		{"not the assignee", mira, image, pngBytes, 403},
	} {
		if s, raw := postProofFile(t, tc.token, tc.path, "x.png", tc.body); s != tc.status {
			t.Errorf("%s = %d %s", tc.name, s, raw)
		}
	}
	if s, raw := send(t, budi, "PATCH", image+"/status", m{"status": "review", "proofUrl": "https://drive.example.com/shot"}); s != 422 || raw != "This task needs an uploaded image as its proof, not a link" {
		t.Errorf("a link to an Image task = %d %q", s, raw)
	}
	if files := proofFiles(t); len(files) != 0 {
		t.Errorf("files left = %v", files)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE id = ? AND status = 'review'", variantTask(t, out, "web-needs-proof")); n != 0 {
		t.Error("the Image task moved")
	}
}

func TestProofAFailedMoveLeavesNoFile(t *testing.T) {
	_, out, _ := seedVariants(t)
	clearProofs(t)
	id := variantTask(t, out, "web-needs-proof")
	// A sub-task still open holds the parent back (0028), after the file is read.
	mustExec(t, `INSERT INTO tasks (code, division_id, project_id, creator_id, assignee_id, parent_id, name, priority_level, status, created_at, updated_at)
		SELECT CONCAT(code, '-S'), division_id, project_id, creator_id, assignee_id, id, 'Open sub-task', 2, 'waiting', UTC_TIMESTAMP(), UTC_TIMESTAMP() FROM tasks WHERE id = ?`, id)
	if s, raw := postProofFile(t, variantUser(t, "budi"), fmt.Sprintf("/tasks/%d", id), "x.png", pngOf(t, twoHalves(4, 4, red, blue))); s != 409 {
		t.Errorf("= %d %s", s, raw)
	}
	if files := proofFiles(t); len(files) != 0 {
		t.Errorf("files left = %v", files)
	}
}

func driveIDOf(t *testing.T, taskID int64) *string {
	t.Helper()
	var id *string
	if err := testDB.QueryRow("SELECT drive_file_id FROM proofs WHERE task_id = ? ORDER BY id DESC LIMIT 1", taskID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// v2-A37: the proof is in its Drive folder, and opens after the disk is wiped.
func TestProofGoesToDriveAndOutlivesTheDisk(t *testing.T) {
	_, out, _ := seedVariants(t)
	f := withDrive(t)
	id := variantTask(t, out, "web-needs-proof")
	path := fmt.Sprintf("/tasks/%d", id)
	budi := variantUser(t, "budi")
	if s, raw := postProofFile(t, budi, path, "release shot.png", pngOf(t, twoHalves(60, 40, red, blue))); s != 200 {
		t.Fatalf("= %d %s", s, raw)
	}
	driveID := driveIDOf(t, id)
	if driveID == nil {
		t.Fatal("no drive_file_id")
	}
	key := one[string](t, "SELECT file FROM proofs WHERE drive_file_id = ?", *driveID)
	if f.path(*driveID) != key || !strings.HasPrefix(key, "Tasko App/projects/tasko-web/tasks/") || !strings.Contains(key, "/proofs/") {
		t.Errorf("key %s, in Drive at %s", key, f.path(*driveID))
	}
	os.RemoveAll(filepath.Join(testMediaDir, "Tasko App"))
	res := open(t, detailOf(t, budi, path).Proofs[0].URL)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if got := res.Header.Get("Content-Disposition"); res.StatusCode != 200 || decoded(t, body).Bounds().Dx() != 60 || got != `inline; filename="release shot.jpg"` {
		t.Errorf("open = %d %q", res.StatusCode, got)
	}
}

func TestProofWithDriveDownLeavesTheTaskAsItWas(t *testing.T) {
	_, out, _ := seedVariants(t)
	f := withDrive(t)
	f.fail = 403
	id := variantTask(t, out, "web-needs-proof")
	before := one[int](t, "SELECT COUNT(*) FROM proofs WHERE task_id = ?", id)
	if s, raw := postProofFile(t, variantUser(t, "budi"), fmt.Sprintf("/tasks/%d", id), "x.png", pngOf(t, twoHalves(4, 4, red, blue))); s != 503 || raw != "The file could not be saved. Try again" {
		t.Errorf("= %d %s", s, raw)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM proofs WHERE task_id = ?", id); n != before || one[string](t, "SELECT status FROM tasks WHERE id = ?", id) == "review" || len(proofFiles(t)) != 0 {
		t.Errorf("%d proofs, files %v", n, proofFiles(t))
	}
}

// The task is moved by someone else while its file is on the way to Drive.
func TestProofThatLosesTheRaceGoesToTheTrash(t *testing.T) {
	_, out, _ := seedVariants(t)
	f := withDrive(t)
	id := variantTask(t, out, "web-needs-proof")
	before := one[int](t, "SELECT COUNT(*) FROM proofs WHERE task_id = ?", id)
	f.onUpload = func() { mustExec(t, "UPDATE tasks SET status = 'waiting' WHERE id = ?", id) }
	if s, raw := postProofFile(t, variantUser(t, "budi"), fmt.Sprintf("/tasks/%d", id), "x.png", pngOf(t, twoHalves(4, 4, red, blue))); s != 409 {
		t.Errorf("= %d %s", s, raw)
	}
	file := f.nodes[len(f.nodes)-1]
	if file.body == nil || !file.Trashed || len(proofFiles(t)) != 0 {
		t.Errorf("in Drive %+v, on disk %v", file, proofFiles(t))
	}
	if n := one[int](t, "SELECT COUNT(*) FROM proofs WHERE task_id = ?", id); n != before {
		t.Errorf("%d proofs", n)
	}
}

func TestProofImageTitles(t *testing.T) {
	for name, want := range map[string]string{"release shot.png": "release shot", "v1.2.jpg": "v1.2", ".png": "image", "proof": "proof"} {
		if got := imageTitle(name); got != want {
			t.Errorf("imageTitle(%q) = %q", name, got)
		}
	}
}
