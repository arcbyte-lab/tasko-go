package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"sync"
	"testing"
)

// Ported from tasko-cloudflare: tasks.test.ts and create-and-review.test.ts
// (create, update, archive and the proof rule).

func TestCreateInPrivateAPersonalTask(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	s, raw := send(t, mira, "POST", "/tabs/private/0/tasks", m{"name": " Call mum ", "priority": 3, "dueDate": "2026-10-10T09:30:00.000Z"})
	if s != 201 {
		t.Fatalf("= %d %s", s, raw)
	}
	matches(t, taskOut(t, raw), m{"name": "Call mum", "priority": 3, "status": "todo", "personal": true, "code": nil, "creatorId": 1, "dueDate": "2026-10-10T09:30:00Z"})
	if u := one[int](t, "SELECT user_id FROM personal_tasks WHERE title = 'Call mum'"); u != 1 {
		t.Errorf("owner = %d", u)
	}
}

func TestCreateInADivision(t *testing.T) {
	resetDB(t)
	_, raw := send(t, asUser(t, "mira"), "POST", "/tabs/division/1/tasks", m{"name": "Rotate keys", "priority": 2, "assigneeId": 3})
	got := taskOut(t, raw)
	matches(t, got, m{"code": "TECH-0002", "status": "waiting", "assigneeId": 3, "creatorId": 1, "personal": false})
	if row := one[string](t, "SELECT CONCAT_WS('|', division_id, IFNULL(project_id, 'null'), creator_id) FROM tasks WHERE id = ?", got["id"]); row != "1|null|1" {
		t.Errorf("row = %s", row)
	}
}

func TestCreateInAProjectTheDivisionComesFromTheProject(t *testing.T) {
	resetDB(t)
	_, raw := send(t, asUser(t, "mira"), "POST", "/tabs/project/1/tasks", m{"name": "Ship beta", "priority": 4, "description": "TestFlight first"})
	got := taskOut(t, raw)
	matches(t, got, m{"code": "TECH-0002", "description": "TestFlight first", "assigneeId": nil})
	if row := one[string](t, "SELECT CONCAT_WS('|', division_id, project_id) FROM tasks WHERE id = ?", got["id"]); row != "1|1" {
		t.Errorf("row = %s", row)
	}
}

func TestCreateNumbersCodesPerDivisionWithoutCollisionsEvenInParallel(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	codes := make([]string, 5)
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Go(func() {
			s, raw := call(t, "POST", "/tabs/project/2/tasks", mira, m{"name": fmt.Sprintf("t%d", i), "priority": 2})
			if s != 201 {
				t.Errorf("t%d = %d %s", i, s, raw)
				return
			}
			var out struct{ Code string }
			json.Unmarshal([]byte(raw), &out)
			codes[i] = out.Code
		})
	}
	wg.Wait()
	sort.Strings(codes)
	if !slices.Equal(codes, []string{"TECH-0002", "TECH-0003", "TECH-0004", "TECH-0005", "TECH-0006"}) {
		t.Errorf("codes = %v", codes)
	}
	mustExec(t, "INSERT INTO divisions (id, prefix, name, slug) VALUES (2, 'OPS', 'ops', 'ops')")
	mustExec(t, "INSERT INTO division_members (user_id, division_id, role_type) VALUES (1, 2, 'member')")
	if _, raw := send(t, mira, "POST", "/tabs/division/2/tasks", m{"name": "x", "priority": 2}); taskOut(t, raw)["code"] != "OPS-0001" {
		t.Errorf("= %s", raw)
	}
}

func TestCreateReadsAPrefixLiterally(t *testing.T) {
	resetDB(t)
	mustExec(t, "INSERT INTO divisions (id, prefix, name, slug) VALUES (2, 'T_', 't', 't')")
	mustExec(t, "INSERT INTO division_members (user_id, division_id, role_type) VALUES (1, 2, 'member')")
	mustExec(t, "INSERT INTO divisions (id, prefix, name, slug) VALUES (3, 'tech', 'lower', 'lower')")
	mustExec(t, "INSERT INTO division_members (user_id, division_id, role_type) VALUES (1, 3, 'member')")
	mira := asUser(t, "mira")
	if _, raw := send(t, mira, "POST", "/tabs/division/2/tasks", m{"name": "x", "priority": 2}); taskOut(t, raw)["code"] != "T_-0001" {
		t.Errorf("T_ = %s", raw)
	}
	if _, raw := send(t, mira, "POST", "/tabs/division/3/tasks", m{"name": "x", "priority": 2}); taskOut(t, raw)["code"] != "tech-0001" {
		t.Errorf("tech = %s", raw)
	}
}

func TestCreateRejectsAnAssigneeFromOutsideTheTab(t *testing.T) {
	resetDB(t)
	mustExec(t, "INSERT INTO users (id, name, email, password) VALUES (8, 'Gita', 'gita@arcbyte.dev', '!')")
	mira := asUser(t, "mira")
	if s := status(t, mira, "POST", "/tabs/project/1/tasks", m{"name": "x", "priority": 2, "assigneeId": 8}); s != 422 {
		t.Errorf("outsider = %d", s)
	}
	if s := status(t, mira, "POST", "/tabs/private/0/tasks", m{"name": "x", "priority": 2, "assigneeId": 1}); s != 422 {
		t.Errorf("private = %d", s)
	}
}

func TestCreateRejectsABadBodyAndATabTheViewerIsNotIn(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	for _, b := range []m{{"priority": 2}, {"name": "x", "priority": 5}, {"name": "x", "priority": 2, "dueDate": "soon"}} {
		if s := status(t, mira, "POST", "/tabs/project/1/tasks", b); s != 400 {
			t.Errorf("%v = %d", b, s)
		}
	}
	for _, due := range []string{"March 5", "2026-02-30", "2026-13-01", "1"} {
		if s := status(t, mira, "POST", "/tabs/project/1/tasks", m{"name": "x", "priority": 2, "dueDate": due}); s != 400 {
			t.Errorf("%s = %d", due, s)
		}
	}
	if s := status(t, mira, "POST", "/tabs/project/1/tasks", m{"name": "x", "priority": 2, "dueDate": "2026-02-28"}); s != 201 {
		t.Errorf("2026-02-28 = %d", s)
	}
	for _, b := range []string{"null", `"x"`, "5", "[]"} {
		if s := status(t, mira, "POST", "/tabs/project/1/tasks", json.RawMessage(b)); s != 400 {
			t.Errorf("POST %s = %d", b, s)
		}
		if s := status(t, mira, "PATCH", "/tasks/2", json.RawMessage(b)); s != 400 {
			t.Errorf("PATCH %s = %d", b, s)
		}
	}
	if s := status(t, mira, "POST", "/tabs/private/5/tasks", m{"name": "x", "priority": 2}); s != 404 {
		t.Errorf("private 5 = %d", s)
	}
	mustExec(t, "DELETE FROM project_members WHERE project_id = 1 AND user_id = 1")
	if s := status(t, mira, "POST", "/tabs/project/1/tasks", m{"name": "x", "priority": 2}); s != 403 {
		t.Errorf("not a member = %d", s)
	}
}

// --- tasks.test.ts: archive ---

func TestArchiveByTheCreator(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana") // task 2's creator
	before := len(getJSON[[]task](t, ana, "/tabs/project/1/tasks"))
	if s := status(t, ana, "POST", "/tasks/2/archive", m{}); s != 204 {
		t.Errorf("= %d", s)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE id = 2 AND cancelled_date IS NOT NULL"); n != 1 {
		t.Error("no cancelled_date")
	}
	if after := len(getJSON[[]task](t, ana, "/tabs/project/1/tasks")); after != before-1 {
		t.Errorf("tab has %d, want %d", after, before-1)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM activity_logs WHERE action = 'task.archived' AND subject_id = 2"); n != 1 {
		t.Errorf("%d log rows", n)
	}
	if s := status(t, ana, "POST", "/tasks/2/archive", m{}); s != 409 {
		t.Errorf("again = %d", s)
	}
}

func TestArchivedTaskRefusesEveryChangeButCanBeRead(t *testing.T) {
	resetDB(t)
	mira, ana := asUser(t, "mira"), asUser(t, "ana")
	send(t, ana, "POST", "/tasks/2/archive", m{})
	for _, c := range []struct {
		token, method, path string
		body                any
	}{
		{mira, "PATCH", "/tasks/2", m{"name": "x"}},
		{mira, "PATCH", "/tasks/2/status", m{"status": "inProgress"}},
		{mira, "POST", "/tasks/2/subtasks", m{"name": "x"}},
		{mira, "POST", "/tasks/2/comments", m{"body": "x"}},
		{ana, "POST", "/tasks/2/reviews", m{"approve": true}},
		{mira, "POST", "/tasks/2/deadline-requests", m{"newDue": "2099-12-01T10:00:00Z", "reason": "x"}},
	} {
		if s := status(t, c.token, c.method, c.path, c.body); s != 409 {
			t.Errorf("%s %s = %d", c.method, c.path, s)
		}
	}
	for _, path := range []string{"/tasks/2", "/tasks/2/detail"} {
		if s := status(t, mira, "GET", path, nil); s != 200 {
			t.Errorf("%s = %d", path, s)
		}
	}
}

func TestArchiveOnlyTheCreatorInsideTheViewersTabs(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	if s := status(t, mira, "POST", "/tasks/2/archive", m{}); s != 403 {
		t.Errorf("the assignee = %d", s)
	}
	if s := status(t, asUser(t, "budi"), "POST", "/tasks/2/archive", m{}); s != 403 {
		t.Errorf("a member = %d", s)
	}
	if s := status(t, mira, "POST", "/tasks/9999/archive", m{}); s != 404 {
		t.Errorf("unknown = %d", s)
	}
}

// --- tasks.test.ts: update ---

func TestUpdateChangesOnlyTheFieldsSent(t *testing.T) {
	resetDB(t)
	_, raw := send(t, asUser(t, "ana"), "PATCH", "/tasks/2", m{"name": "Port the tokens", "priority": 1, "dueDate": nil, "assigneeId": 3})
	matches(t, taskOut(t, raw), m{"id": 2, "name": "Port the tokens", "priority": 1, "dueDate": nil, "assigneeId": 3, "status": "waiting", "code": "TA-0012"})
}

func TestUpdateAPersonalTaskMapsNameAndDescription(t *testing.T) {
	resetDB(t)
	_, raw := send(t, asUser(t, "mira"), "PATCH", "/personal-tasks/2", m{"name": "Renew ID", "description": "bring photos"})
	matches(t, taskOut(t, raw), m{"name": "Renew ID", "description": "bring photos", "personal": true})
	if row := one[string](t, "SELECT CONCAT_WS('|', title, note) FROM personal_tasks WHERE id = 2"); row != "Renew ID|bring photos" {
		t.Errorf("row = %s", row)
	}
}

func TestUpdateDoesNotTouchStatusAndChecksTheAssigneeAndTheViewer(t *testing.T) {
	resetDB(t)
	send(t, asUser(t, "mira"), "PATCH", "/tasks/2", m{"status": "done"})
	if s := one[string](t, "SELECT status FROM tasks WHERE id = 2"); s != "waiting" {
		t.Errorf("status = %s", s)
	}
	ana := asUser(t, "ana")
	if s := status(t, ana, "PATCH", "/tasks/2", m{"assigneeId": 99}); s != 422 {
		t.Errorf("unknown assignee = %d", s)
	}
	if s := status(t, ana, "PATCH", "/personal-tasks/2", m{"name": "x"}); s != 404 {
		t.Errorf("Mira's personal task = %d", s)
	}
}

func TestUpdateAnAssigneeCanResendTheDueDateButNotChangeIt(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "UPDATE tasks SET due_date = '2099-01-01 10:00:00' WHERE id = 2")
	if s := status(t, mira, "PATCH", "/tasks/2", m{"dueDate": "2099-01-01T10:00:00Z", "name": "same date"}); s != 200 {
		t.Errorf("unchanged = %d", s)
	}
	if s := status(t, mira, "PATCH", "/tasks/2", m{"dueDate": "2099-02-01T10:00:00Z"}); s != 403 {
		t.Errorf("assignee moves it = %d", s)
	}
	if s := status(t, mira, "PATCH", "/tasks/2", m{"dueDate": nil}); s != 403 {
		t.Errorf("assignee clears it = %d", s)
	}
	if d := one[string](t, "SELECT due_date FROM tasks WHERE id = 2"); d != "2099-01-01 10:00:00" {
		t.Errorf("due = %s", d)
	}
	if s := status(t, asUser(t, "ana"), "PATCH", "/tasks/2", m{"dueDate": "2099-02-01T10:00:00Z"}); s != 200 {
		t.Errorf("creator = %d", s)
	}
}

func TestUpdateWhoEditsAndWhoReassigns(t *testing.T) {
	resetDB(t)
	// Task 2 on tasko-app: assigned to Mira, created by Ana (also its PIC); Budi is a plain member.
	mira, budi := asUser(t, "mira"), asUser(t, "budi")
	for _, c := range []struct {
		token string
		body  m
		want  int
		why   string
	}{
		{mira, m{"name": "Port tokens"}, 200, "assignee edits"},
		{mira, m{"assigneeId": 1, "priority": 3}, 200, "same assignee is not a reassign"},
		{mira, m{"assigneeId": 3}, 403, "assignee reassigns"},
		{budi, m{"name": "mine now"}, 403, "member edits"},
		{budi, m{"assigneeId": 3}, 403, "member takes it"},
		{asUser(t, "ana"), m{"assigneeId": 3}, 200, "creator reassigns"},
	} {
		if s := status(t, c.token, "PATCH", "/tasks/2", c.body); s != c.want {
			t.Errorf("%s = %d, want %d", c.why, s, c.want)
		}
	}
}

// --- tasks.test.ts: sub-tasks ---

func TestCreateTakesAProofRule(t *testing.T) {
	seedVariants(t)
	web := idOfName(t, "projects", "tasko-web")
	mira := variantUser(t, "mira")
	for _, r := range []any{"image", "file", "link", nil} {
		name := fmt.Sprintf("Proof %v", r)
		if s := status(t, mira, "POST", fmt.Sprintf("/tabs/project/%d/tasks", web), m{"name": name, "priority": 2, "proofRule": r}); s != 201 {
			t.Errorf("%v = %d", r, s)
		}
		got := one[string](t, "SELECT CONCAT(IFNULL(required_proof_type, 'null'), '|', IFNULL(reviewer_id, 'null')) FROM tasks WHERE name = ?", name)
		if want := fmt.Sprintf("%v|null", r); (r == nil && got != "null|null") || (r != nil && got != want) {
			t.Errorf("%v stored %s", r, got)
		}
	}
	if s := status(t, mira, "POST", fmt.Sprintf("/tabs/project/%d/tasks", web), m{"name": "x", "priority": 2, "proofRule": "video"}); s != 400 {
		t.Errorf("video = %d", s)
	}
	if s := status(t, mira, "POST", "/tabs/private/0/tasks", m{"name": "x", "priority": 2, "proofRule": "link"}); s != 400 {
		t.Errorf("private = %d", s)
	}
}
