package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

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
