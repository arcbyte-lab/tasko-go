package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Ported from tasko-cloudflare: discussions.test.ts,
// discussion-variants.test.ts, logs.test.ts, media.test.ts,
// media-variants.test.ts, and the cases moved here: read-only.test.ts's
// Discussion rows and tabs-cancelled.test.ts's Media.

type discussionsJSON struct {
	Unread      int          `json:"unread"`
	Discussions []discussion `json:"discussions"`
}

// comment adds a comment ago (a MySQL interval, "1 MINUTE") before now.
func comment(t *testing.T, taskID, userID int64, text, ago string) {
	t.Helper()
	mustExec(t, "INSERT INTO comments (task_id, user_id, comment, created_at, updated_at) VALUES (?, ?, ?, UTC_TIMESTAMP() - INTERVAL "+ago+", UTC_TIMESTAMP())", taskID, userID, text)
}

// --- discussions.test.ts ---

func TestDiscussionsListATaskWithCommentsItsLastMessageAndWhatIsUnread(t *testing.T) {
	resetDB(t)
	l := getJSON[discussionsJSON](t, asUser(t, "mira"), "/discussions")
	if len(l.Discussions) != 1 {
		t.Fatalf("= %+v", l)
	}
	d := l.Discussions[0]
	if d.TaskID != 5 || *d.Code != "TW-0041" || d.Name != "Fix login redirect" || d.Tab.Kind != "project" || d.Tab.Name != "tasko-web" ||
		d.Last.Author.ID != 3 || d.Last.Body != "Can this ship before Friday's release?" || d.Unread != 2 || !strings.HasSuffix(*d.Last.CreatedAt, "Z") {
		t.Errorf("= %+v", d)
	}
	if l.Unread != 1 {
		t.Errorf("unread chats = %d", l.Unread)
	}
}

func TestDiscussionsNewestFirstTheViewersOwnMessageIsNotUnread(t *testing.T) {
	resetDB(t)
	comment(t, 1, 2, "Ping", "10 MINUTE")
	comment(t, 1, 1, "On it", "1 MINUTE")
	l := getJSON[discussionsJSON](t, asUser(t, "mira"), "/discussions")
	if got := names(l.Discussions, func(d discussion) string { return fmt.Sprint(d.TaskID) }); !slices.Equal(got, []string{"1", "5"}) {
		t.Errorf("= %v", got)
	}
	if d := l.Discussions[0]; d.Last.Body != "On it" || d.Unread != 1 {
		t.Errorf("first = %+v", d)
	}
}

func TestDiscussionsOpeningAConversationReadsIt(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	if s := status(t, mira, "POST", "/discussions/5/read", nil); s != 204 {
		t.Errorf("= %d", s)
	}
	if l := getJSON[discussionsJSON](t, mira, "/discussions"); l.Discussions[0].Unread != 0 || l.Unread != 0 {
		t.Errorf("after reading = %+v", l)
	}
	// Read again: the row is updated, not doubled.
	if s := status(t, mira, "POST", "/discussions/5/read", nil); s != 204 {
		t.Errorf("again = %d", s)
	}
	mustExec(t, "UPDATE discussion_reads SET last_read_at = UTC_TIMESTAMP() - INTERVAL 10 MINUTE")
	comment(t, 5, 2, "One more thing", "1 MINUTE")
	if l := getJSON[discussionsJSON](t, mira, "/discussions"); l.Discussions[0].Unread != 1 {
		t.Errorf("after a new comment = %d", l.Discussions[0].Unread)
	}
}

func TestDiscussionsSearchByTaskNameOrCode(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	comment(t, 1, 2, "Ping", "1 MINUTE")
	ids := func(q string) []string {
		return names(getJSON[discussionsJSON](t, mira, "/discussions?q="+q).Discussions, func(d discussion) string { return fmt.Sprint(d.TaskID) })
	}
	if got := ids("login"); !slices.Equal(got, []string{"5"}) {
		t.Errorf("login = %v", got)
	}
	if got := ids("ta-0011"); !slices.Equal(got, []string{"1"}) {
		t.Errorf("ta-0011 = %v", got)
	}
	if got := ids("nothing"); len(got) != 0 {
		t.Errorf("nothing = %v", got)
	}
}

func TestDiscussionsLeaveOutArchivedTasksDeletedCommentsAndOtherTabs(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	empty := func(why string) {
		if _, raw := call(t, "GET", "/discussions", mira, nil); raw != `{"unread":0,"discussions":[]}` {
			t.Errorf("%s: %s", why, raw)
		}
	}
	mustExec(t, "UPDATE tasks SET cancelled_date = UTC_TIMESTAMP() WHERE id = 5")
	empty("archived")
	mustExec(t, "UPDATE tasks SET cancelled_date = NULL WHERE id = 5")
	mustExec(t, "UPDATE comments SET deleted_at = UTC_TIMESTAMP()")
	empty("deleted")
	mustExec(t, "UPDATE comments SET deleted_at = NULL")
	mustExec(t, "DELETE FROM project_members WHERE user_id = 1 AND project_id = 2")
	empty("not a member")
}

func TestDiscussionsMarkingReadFollowsTheTasksTabs(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "DELETE FROM project_members WHERE user_id = 1 AND project_id = 2")
	if s := status(t, mira, "POST", "/discussions/5/read", nil); s != 403 {
		t.Errorf("outside = %d", s)
	}
	if s := status(t, mira, "POST", "/discussions/9999/read", nil); s != 404 {
		t.Errorf("missing = %d", s)
	}
}

// --- discussion-variants.test.ts, read-only.test.ts's rows ---

func TestDiscussionVariants(t *testing.T) {
	seedVariants(t)
	mira := variantUser(t, "mira")
	l := getJSON[discussionsJSON](t, mira, "/discussions")
	got := names(l.Discussions, func(d discussion) string { return d.Name })
	want := []string{"Publish the changelog", "Reply to the design review", "Fix the broken sign-up link", "Reconcile the onboarding", "Renew SSL certificate", "Migrate CMS users"}
	if len(got) != len(want) {
		t.Fatalf("= %v", got)
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("%d = %s, want %s", i, got[i], want[i])
		}
	}
	row := func(prefix string) discussion {
		for _, d := range l.Discussions {
			if strings.HasPrefix(d.Name, prefix) {
				return d
			}
		}
		t.Fatalf("no %s", prefix)
		return discussion{}
	}
	if l.Unread != 2 || row("Reply to the design review").Unread != 2 || row("Fix the broken sign-up link").Unread != 1 {
		t.Errorf("unread = %d, %d, %d", l.Unread, row("Reply to the design review").Unread, row("Fix the broken sign-up link").Unread)
	}
	if row("Publish the changelog").Last.Author.Name != "Mira" || len(row("Reconcile").Last.Body) <= 150 || row("Renew SSL certificate").Tab.Kind != "division" {
		t.Error("her own last word, a long comment, a division task")
	}
	if d := row("Migrate CMS users"); d.Tab.Name != "legacy-cms" || d.Unread != 0 {
		t.Errorf("cancelled = %+v", d)
	}
	// read-only.test.ts: on each row.
	for name, want := range map[string]bool{"Migrate CMS users": true, "Reply to the design review": false, "Renew SSL certificate": false} {
		if row(name).ReadOnly != want {
			t.Errorf("%s readOnly = %v", name, row(name).ReadOnly)
		}
	}
	days := one[int](t, `SELECT COUNT(DISTINCT DATE(c.created_at + INTERVAL 7 HOUR)) FROM comments c JOIN tasks t ON t.id = c.task_id WHERE t.name = 'Fix the broken sign-up link'`)
	if days <= 1 {
		t.Errorf("thread over %d days", days)
	}
	if got := names(getJSON[discussionsJSON](t, mira, "/discussions?q=sign-up").Discussions, func(d discussion) string { return d.Name }); !slices.Equal(got, []string{"Fix the broken sign-up link"}) {
		t.Errorf("sign-up = %v", got)
	}
	if n := len(getJSON[discussionsJSON](t, mira, "/discussions?q="+url.QueryEscape(*l.Discussions[0].Code)).Discussions); n != 1 {
		t.Errorf("by code = %d", n)
	}
}

// --- logs.test.ts (division 1: Ana admin, Citra made supervisor; project
// 1: Ana PIC, Mira and Citra members; project 2: Mira owner) ---

type logPageJSON struct {
	Items []logItem `json:"items"`
	Next  *int64    `json:"next"`
}

type logTokens struct{ mira, ana, citra, budi string }

func logsSetup(t *testing.T) logTokens {
	t.Helper()
	resetDB(t)
	mustExec(t, "UPDATE division_members SET role_type = 'supervisor' WHERE user_id = 4 AND division_id = 1")
	return logTokens{asUser(t, "mira"), asUser(t, "ana"), asUser(t, "citra"), asUser(t, "budi")}
}

func logActions(t *testing.T, token, path string) []string {
	t.Helper()
	return names(getJSON[logPageJSON](t, token, path).Items, func(i logItem) string { return i.Action + " " + i.Subject.Label })
}

// someActivity is one row of each kind: a division task, a project task, a
// sub-task, a project member.
func someActivity(t *testing.T, k logTokens) {
	send(t, k.ana, "PATCH", "/tasks/23", m{"name": "Renew SSL"})
	send(t, k.ana, "PATCH", "/tasks/1", m{"name": "Set up CI/CD"})
	send(t, k.ana, "POST", "/tasks/1/subtasks", m{"name": "Cache deps"})
	mustExec(t, "INSERT INTO users (id, name, email, password) VALUES (8, 'Gita', 'gita@arcbyte.dev', '!')")
	send(t, k.mira, "POST", "/projects/2/members", m{"userId": 8})
}

func TestLogsDivision(t *testing.T) {
	k := logsSetup(t)
	someActivity(t, k)
	if got := logActions(t, k.citra, "/divisions/1/activity"); !slices.Equal(got, []string{"member.added Gita", "task.renamed Renew SSL"}) {
		t.Errorf("= %v", got)
	}
	if s := status(t, k.mira, "GET", "/divisions/1/activity", nil); s != 403 {
		t.Errorf("a member = %d", s)
	}
	if s := status(t, k.ana, "GET", "/divisions/1/activity", nil); s != 200 {
		t.Errorf("the admin = %d", s)
	}
}

func TestLogsProject(t *testing.T) {
	k := logsSetup(t)
	someActivity(t, k)
	if got := logActions(t, k.ana, "/projects/1/activity"); !slices.Equal(got, []string{"subtask.added Set up CI/CD", "task.renamed Set up CI/CD"}) {
		t.Errorf("project 1 = %v", got)
	}
	if got := logActions(t, k.mira, "/projects/2/activity"); !slices.Equal(got, []string{"member.added Gita"}) {
		t.Errorf("project 2 = %v", got)
	}
	for _, c := range []struct {
		token, path string
		want        int
	}{{k.citra, "/projects/1/activity", 403}, {k.mira, "/projects/1/activity", 403}, {k.mira, "/projects/2/activity", 200}} {
		if s := status(t, c.token, "GET", c.path, nil); s != c.want {
			t.Errorf("%s = %d, want %d", c.path, s, c.want)
		}
	}
}

func TestLogsTask(t *testing.T) {
	k := logsSetup(t)
	someActivity(t, k)
	if got := logActions(t, k.ana, "/tasks/1/activity"); !slices.Equal(got, []string{"subtask.added Set up CI/CD", "task.renamed Set up CI/CD"}) {
		t.Errorf("task 1 = %v", got)
	}
	if got := logActions(t, k.citra, "/tasks/23/activity"); !slices.Equal(got, []string{"task.renamed Renew SSL"}) {
		t.Errorf("task 23 = %v", got)
	}
	for _, c := range []struct {
		token, path string
		want        int
	}{{k.citra, "/tasks/1/activity", 403}, {k.mira, "/tasks/23/activity", 403}, {k.ana, "/tasks/999/activity", 404}} {
		if s := status(t, c.token, "GET", c.path, nil); s != c.want {
			t.Errorf("%s = %d, want %d", c.path, s, c.want)
		}
	}
	can := func(task int, token string) bool {
		return detailOf(t, token, fmt.Sprintf("/tasks/%d", task)).CanViewLog
	}
	if got := []bool{can(1, k.ana), can(1, k.citra), can(23, k.citra), can(23, k.mira)}; !slices.Equal(got, []bool{true, false, true, false}) {
		t.Errorf("canViewLog = %v", got)
	}
}

func TestLogsUser(t *testing.T) {
	k := logsSetup(t)
	send(t, k.ana, "POST", "/tasks/1/comments", m{"body": "Use the shared runner"})
	send(t, k.ana, "POST", "/tasks/23/comments", m{"body": "Due Friday"})
	send(t, k.mira, "PATCH", "/tasks/2/status", m{"status": "inProgress"})
	send(t, k.budi, "POST", "/tasks/3/comments", m{"body": "On her task"})
	send(t, k.ana, "POST", "/tasks/7/comments", m{"body": "Not about her"})
	want := []string{"comment.added Draft API contract", "task.started Port theme tokens", "comment.added Renew SSL certificate", "comment.added Set up CI"}
	if got := logActions(t, k.mira, "/users/1/activity"); !slices.Equal(got, want) {
		t.Errorf("her own = %v", got)
	}
}

func TestLogsUserALeadSeesOnlyRowsFromLogsTheyOpen(t *testing.T) {
	k := logsSetup(t)
	send(t, k.ana, "POST", "/tasks/1/comments", m{"body": "Use the shared runner"})
	send(t, k.ana, "POST", "/tasks/23/comments", m{"body": "Due Friday"})
	if got := logActions(t, k.citra, "/users/1/activity"); !slices.Equal(got, []string{"comment.added Renew SSL certificate"}) {
		t.Errorf("Citra = %v", got)
	}
	if got := logActions(t, k.ana, "/users/1/activity"); !slices.Equal(got, []string{"comment.added Renew SSL certificate", "comment.added Set up CI"}) {
		t.Errorf("Ana = %v", got)
	}
	if s := status(t, k.budi, "GET", "/users/1/activity", nil); s != 403 {
		t.Errorf("a member = %d", s)
	}
	if s := status(t, k.ana, "GET", "/users/999/activity", nil); s != 404 {
		t.Errorf("unknown = %d", s)
	}
}

func TestLogsARowInFull(t *testing.T) {
	k := logsSetup(t)
	send(t, k.ana, "PATCH", "/tasks/1", m{"assigneeId": 3})
	_, raw := call(t, "GET", "/tasks/1/activity", k.ana, nil)
	r := decode[logPageJSON](t, raw).Items[0]
	if r.Action != "task.assigned" || *r.Actor.ID != 2 || *r.Actor.Name != "Ana" || r.Subject != (logSubject{"task", 1, "Set up CI"}) ||
		*r.Target != (idName{3, "Budi"}) || r.Tab.Kind != "project" || *r.Tab.ID != 1 || *r.Tab.Name != "tasko-app" ||
		string(r.Changes) != `{"assigneeId":[1,3],"assigneeName":"Budi"}` || !strings.HasSuffix(*r.Created, "Z") {
		t.Errorf("= %s", raw)
	}
}

func TestLogsPagesOf50NewestFirstWithBefore(t *testing.T) {
	k := logsSetup(t)
	for i := range 120 {
		mustExec(t, `INSERT INTO activity_logs (actor_id, actor_name, action, subject_type, subject_id, subject_label, division_id, created_at)
			VALUES (2, 'Ana', 'task.renamed', 'task', 23, ?, 1, UTC_TIMESTAMP())`, fmt.Sprintf("n%d", i))
	}
	first := getJSON[logPageJSON](t, k.ana, "/divisions/1/activity")
	if len(first.Items) != 50 || first.Items[0].Subject.Label != "n119" || first.Next == nil || *first.Next != first.Items[49].ID {
		t.Fatalf("first = %d items, %s, next %v", len(first.Items), first.Items[0].Subject.Label, first.Next)
	}
	second := getJSON[logPageJSON](t, k.ana, fmt.Sprintf("/divisions/1/activity?before=%d", *first.Next))
	if second.Items[0].Subject.Label != "n69" {
		t.Errorf("second starts at %s", second.Items[0].Subject.Label)
	}
	third := getJSON[logPageJSON](t, k.ana, fmt.Sprintf("/divisions/1/activity?before=%d", *second.Next))
	if len(third.Items) != 20 || third.Next != nil {
		t.Errorf("third = %d, next %v", len(third.Items), third.Next)
	}
	if s := status(t, k.ana, "GET", "/divisions/1/activity?before=x", nil); s != 400 {
		t.Errorf("before=x = %d", s)
	}
}

// --- media.test.ts ---

type foldersJSON struct {
	Projects  []mediaFolder `json:"projects"`
	Divisions []mediaFolder `json:"divisions"`
}

type taskFilesJSON struct {
	Task struct {
		ID   int64   `json:"id"`
		Code *string `json:"code"`
		Name string  `json:"name"`
	} `json:"task"`
	Files []mediaFile `json:"files"`
}

// outsider is someone with no division or project, with Mira's password.
func outsider(t *testing.T) string {
	mustExec(t, `INSERT INTO users (id, name, email, password, must_change_password, created_at, updated_at)
		SELECT 50, 'Zed', 'zed@arcbyte.dev', password, 0, created_at, updated_at FROM users WHERE id = 1`)
	return login(t, "zed@arcbyte.dev")
}

// open follows a signed link the way the app's image widget does: no login.
func open(t *testing.T, link string) *http.Response {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	res, err := testApp.Test(httptest.NewRequest("GET", u.RequestURI(), nil))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// putMedia writes a file under the test MEDIA_DIR: what env.MEDIA.put did.
func putMedia(t *testing.T, key string, body []byte) {
	t.Helper()
	path := filepath.Join(testMediaDir, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(path) })
}

func TestMediaFoldersListTheViewersProjectsAndDivisions(t *testing.T) {
	resetDB(t)
	f := getJSON[foldersJSON](t, asUser(t, "mira"), "/media/folders")
	if got := names(f.Projects, func(x mediaFolder) string { return x.Name }); !slices.Equal(got, []string{"tasko-app", "tasko-web"}) {
		t.Errorf("projects = %v", got)
	}
	// Three attachments on TW-0041, a proof each on TW-0043 and TW-0048.
	web := f.Projects[1]
	if web.Kind != "project" || web.ID != 2 || *web.Division != "tech" || web.Files != 5 || !strings.HasSuffix(*web.LastUpdated, "Z") {
		t.Errorf("tasko-web = %+v", web)
	}
	if app := f.Projects[0]; app.Files != 0 || app.LastUpdated != nil {
		t.Errorf("tasko-app = %+v", app)
	}
	if len(f.Divisions) != 1 || f.Divisions[0].Kind != "division" || f.Divisions[0].ID != 1 || f.Divisions[0].Name != "tech" || f.Divisions[0].Files != 1 || f.Divisions[0].Division != nil {
		t.Errorf("divisions = %+v", f.Divisions)
	}
}

func TestMediaAProjectsTaskFoldersNewestFirst(t *testing.T) {
	resetDB(t)
	_, raw := call(t, "GET", "/media/folders/project/2", asUser(t, "mira"), nil)
	if !strings.HasPrefix(raw, `{"kind":"project","id":2,"name":"tasko-web","tasks":[`) {
		t.Errorf("= %s", raw)
	}
	got := names(decode[struct{ Tasks []taskFolder }](t, raw).Tasks, func(x taskFolder) string { return fmt.Sprint(*x.Code, " ", x.Files) })
	if !slices.Equal(got, []string{"TW-0041 3", "TW-0043 1", "TW-0048 1"}) {
		t.Errorf("tasks = %v", got)
	}
}

func TestMediaADivisionFolderHoldsOnlyItsTasksOutsideAnyProject(t *testing.T) {
	resetDB(t)
	tasks := getJSON[struct{ Tasks []taskFolder }](t, asUser(t, "mira"), "/media/folders/division/1").Tasks
	if len(tasks) != 1 || tasks[0].TaskID != 23 || *tasks[0].Code != "TECH-0001" || tasks[0].Files != 1 {
		t.Errorf("= %+v", tasks)
	}
}

func TestMediaAnArchivedTaskDropsOut(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "UPDATE tasks SET cancelled_date = UTC_TIMESTAMP() WHERE id = 5")
	if f := getJSON[foldersJSON](t, mira, "/media/folders"); f.Projects[1].Files != 2 {
		t.Errorf("files = %d", f.Projects[1].Files)
	}
	for _, x := range getJSON[struct{ Tasks []taskFolder }](t, mira, "/media/folders/project/2").Tasks {
		if x.TaskID == 5 {
			t.Error("task 5 is listed")
		}
	}
}

func TestMediaFollowsMembership(t *testing.T) {
	resetDB(t)
	zed := outsider(t)
	if _, raw := call(t, "GET", "/media/folders", zed, nil); raw != `{"divisions":[],"projects":[]}` && raw != `{"projects":[],"divisions":[]}` {
		t.Errorf("folders = %s", raw)
	}
	for _, path := range []string{"/media/folders/project/2", "/media/folders/division/1", "/media/tasks/5/files"} {
		if s := status(t, zed, "GET", path, nil); s != 403 {
			t.Errorf("%s = %d", path, s)
		}
	}
}

func TestMediaATasksFilesNewestFirst(t *testing.T) {
	resetDB(t)
	f := getJSON[taskFilesJSON](t, asUser(t, "mira"), "/media/tasks/5/files")
	if f.Task.ID != 5 || *f.Task.Code != "TW-0041" || f.Task.Name != "Fix login redirect" {
		t.Errorf("task = %+v", f.Task)
	}
	if got := names(f.Files, func(x mediaFile) string { return x.Name + " " + x.Type }); !slices.Equal(got, []string{"redirect-notes.pdf document", "login-after.png image", "login-before.png image"}) {
		t.Errorf("files = %v", got)
	}
	x := f.Files[2]
	if !regexp.MustCompile(`^attachment-\d+$`).MatchString(x.ID) || x.Source != "attachment" || *x.Size != 248311 || *x.Mime != "image/png" ||
		*x.Width != 1280 || *x.Height != 720 || x.Uploader != (idName{3, "Budi"}) || !strings.HasSuffix(*x.UploadedAt, "Z") ||
		!regexp.MustCompile(`/media/files/attachment-\d+\?exp=\d+&sig=`).MatchString(x.URL) {
		t.Errorf("= %+v", x)
	}
}

func TestMediaTheImagesAndDocumentsChips(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	fileNames := func(path string) []string {
		return names(getJSON[taskFilesJSON](t, mira, path).Files, func(x mediaFile) string { return x.Name })
	}
	if got := fileNames("/media/tasks/5/files?kind=images"); !slices.Equal(got, []string{"login-after.png", "login-before.png"}) {
		t.Errorf("images = %v", got)
	}
	if got := fileNames("/media/tasks/5/files?kind=documents"); !slices.Equal(got, []string{"redirect-notes.pdf"}) {
		t.Errorf("documents = %v", got)
	}
	proof := getJSON[taskFilesJSON](t, mira, "/media/tasks/7/files").Files
	if len(proof) != 1 || proof[0].Source != "proof" || proof[0].Type != "link" || proof[0].Name != "github.com" ||
		proof[0].URL != "https://github.com/arcbyte-lab/tasko-api/pull/42" || proof[0].Uploader != (idName{3, "Budi"}) {
		t.Errorf("proof = %+v", proof)
	}
	if got := fileNames("/media/tasks/7/files?kind=documents"); len(got) != 0 {
		t.Errorf("a link under documents = %v", got)
	}
	if s := status(t, mira, "GET", "/media/tasks/5/files?kind=videos", nil); s != 400 {
		t.Errorf("videos = %d", s)
	}
}

var png = []byte{0x89, 0x50, 0x4e, 0x47}

func firstImage(t *testing.T, mira string) mediaFile {
	putMedia(t, "tasks/5/login-before.png", png)
	for _, f := range getJSON[taskFilesJSON](t, mira, "/media/tasks/5/files?kind=images").Files {
		if f.Name == "login-before.png" {
			return f
		}
	}
	t.Fatal("no login-before.png")
	return mediaFile{}
}

func TestMediaSignedLinkServesTheFileWithoutALogin(t *testing.T) {
	resetDB(t)
	res := open(t, firstImage(t, asUser(t, "mira")).URL)
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/png" || res.Header.Get("Content-Disposition") != `inline; filename="login-before.png"` ||
		string(body) != string(png) || !strings.HasPrefix(res.Header.Get("Cache-Control"), "private, max-age=") || res.Header.Get("ETag") == "" {
		t.Errorf("= %d %v %v", res.StatusCode, res.Header, body)
	}
}

func TestMediaSignedLinkRefusals(t *testing.T) {
	resetDB(t)
	file := firstImage(t, asUser(t, "mira"))
	if s := open(t, regexp.MustCompile(`sig=.`).ReplaceAllString(file.URL, "sig=x")).StatusCode; s != 403 {
		t.Errorf("a changed signature = %d", s)
	}
	if s := open(t, regexp.MustCompile(`attachment-\d+`).ReplaceAllString(file.URL, "attachment-999")).StatusCode; s != 403 {
		t.Errorf("another file = %d", s)
	}
	if s := open(t, signedURL("test-media-key", "http://x", file.ID, time.Now().Add(-2*time.Hour))).StatusCode; s != 403 {
		t.Errorf("expired = %d", s)
	}
	if s := open(t, "/media/files/task-5?exp=1&sig=x").StatusCode; s != 404 {
		t.Errorf("not a file id = %d", s)
	}
}

func TestMediaARowWhoseFileIsMissingIs404(t *testing.T) {
	resetDB(t)
	docs := getJSON[taskFilesJSON](t, asUser(t, "mira"), "/media/tasks/5/files?kind=documents").Files
	if s := open(t, docs[0].URL).StatusCode; s != 404 {
		t.Errorf("= %d", s)
	}
	// A key that would leave MEDIA_DIR is a missing file too.
	mustExec(t, "UPDATE attachments SET file = '../outside.png' WHERE file = 'tasks/5/redirect-notes.pdf'")
	if s := open(t, docs[0].URL).StatusCode; s != 404 {
		t.Errorf("outside = %d", s)
	}
}

// --- media-variants.test.ts, tabs-cancelled.test.ts's Media ---

func TestMediaVariants(t *testing.T) {
	_, out, _ := seedVariants(t)
	mira := variantUser(t, "mira")
	f := getJSON[foldersJSON](t, mira, "/media/folders")
	var withFiles []string
	for _, p := range f.Projects {
		if p.Files > 0 {
			withFiles = append(withFiles, p.Name)
		}
	}
	for _, want := range []string{"tasko-web", "tasko-app", "old-site", "legacy-cms"} {
		if !slices.Contains(withFiles, want) {
			t.Errorf("no %s in %v (the cancelled legacy-cms stays, 0029)", want, withFiles)
		}
	}
	for _, d := range f.Divisions {
		if d.Name == "tech" && d.Files == 0 {
			t.Error("tech has no files")
		}
	}
	filesOf := func(slug, kind string) []mediaFile {
		return getJSON[taskFilesJSON](t, mira, fmt.Sprintf("/media/tasks/%d/files?kind=%s", variantTask(t, out, slug), kind)).Files
	}
	all := filesOf("web-in-progress", "all")
	if got := names(all, func(x mediaFile) string { return x.Name + " " + x.Type }); !slices.Equal(got, []string{
		"Screenshot 2026-10-06 at 11.51.39.png image", "navbar-mobile.png image", "Navbar spec.pdf document"}) {
		t.Errorf("web-in-progress = %v", got)
	}
	if *all[1].Width != 720 || *all[1].Height != 1280 || *all[1].Size != 142000 || all[2].Width != nil || all[2].Height != nil {
		t.Errorf("dimensions = %+v %+v", all[1], all[2])
	}
	if len(filesOf("web-in-progress", "images")) != 2 || len(filesOf("web-in-progress", "documents")) != 1 {
		t.Error("chips")
	}
	if len(filesOf("web-today", "all")[0].Name) <= 80 {
		t.Error("no long name")
	}
	if got := names(filesOf("web-review", "all"), func(x mediaFile) string { return x.Type }); !slices.Equal(got, []string{"link"}) || len(filesOf("web-review", "images")) != 0 {
		t.Errorf("web-review = %v", got)
	}
	// Every file has a sample, and a signed link serves it.
	attachments := 0
	for _, o := range out.objects {
		if strings.HasPrefix(o.key, "attachments/") {
			attachments++
		}
		if !slices.Contains([]string{"sample-landscape.png", "sample-portrait.png", "sample.pdf", "sample.csv"}, o.sample) {
			t.Errorf("sample %s", o.sample)
		}
	}
	if attachments != len(out.fixture.get("attachments").([]any)) {
		t.Errorf("%d attachment files", attachments)
	}
	for _, o := range out.objects {
		if strings.HasSuffix(o.key, "Screenshot 2026-10-06 at 11.51.39.png") {
			putMedia(t, o.key, png)
		}
	}
	res := open(t, all[0].URL)
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/png" {
		t.Errorf("served = %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
}
