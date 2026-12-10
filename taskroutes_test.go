package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"sync"
	"testing"
)

// Ported from tasko-cloudflare: tasks.test.ts, create-and-review.test.ts and
// status.test.ts.

func send(t *testing.T, token, method, path string, b any) (int, string) {
	t.Helper()
	return call(t, method, path, token, b)
}

func status(t *testing.T, token, method, path string, b any) int {
	t.Helper()
	s, _ := call(t, method, path, token, b)
	return s
}

type m = map[string]any

func taskOut(t *testing.T, raw string) map[string]any { return decode[map[string]any](t, raw) }

// matches is toMatchObject: every key in want is in got, equal.
func matches(t *testing.T, got map[string]any, want m) {
	t.Helper()
	for k, v := range want {
		gv := got[k]
		if n, ok := v.(int); ok {
			v = float64(n)
		}
		if fmt.Sprint(gv) != fmt.Sprint(v) {
			t.Errorf("%s = %v, want %v (in %v)", k, gv, v, got)
		}
	}
}

// --- tasks.test.ts: create ---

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

func TestSubtaskStaysInTheParentsTabWithTheParentsAssignee(t *testing.T) {
	resetDB(t)
	s, raw := send(t, asUser(t, "mira"), "POST", "/tasks/7/subtasks", m{"name": "Check CI"})
	if s != 201 {
		t.Fatalf("= %d %s", s, raw)
	}
	sub := taskOut(t, raw)
	matches(t, sub, m{"parentId": 7, "assigneeId": 3, "status": "waiting", "code": "TECH-0002"})
	if row := one[string](t, "SELECT CONCAT_WS('|', division_id, project_id) FROM tasks WHERE id = ?", sub["id"]); row != "1|2" {
		t.Errorf("row = %s", row)
	}
}

func TestSubtaskStartsUnassignedIfTheParentsAssigneeLeft(t *testing.T) {
	resetDB(t)
	mustExec(t, "DELETE FROM project_members WHERE project_id = 2 AND user_id = 3")
	_, raw := send(t, asUser(t, "mira"), "POST", "/tasks/7/subtasks", m{"name": "Check CI"})
	matches(t, taskOut(t, raw), m{"parentId": 7, "assigneeId": nil})
}

func TestSubtaskIsOneLevelDeep(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	_, raw := send(t, mira, "POST", "/tasks/7/subtasks", m{"name": "Check CI"})
	if s := status(t, mira, "POST", fmt.Sprintf("/tasks/%v/subtasks", taskOut(t, raw)["id"]), m{"name": "x"}); s != 422 {
		t.Errorf("team = %d", s)
	}
	if s := status(t, mira, "POST", "/personal-tasks/7/subtasks", m{"name": "x"}); s != 422 {
		t.Errorf("personal 7 is a sub-task = %d", s)
	}
}

func TestSubtaskPersonalBelongsToTheOwner(t *testing.T) {
	resetDB(t)
	_, raw := send(t, asUser(t, "mira"), "POST", "/personal-tasks/1/subtasks", m{"name": "Pick a TLD"})
	matches(t, taskOut(t, raw), m{"parentId": 1, "personal": true, "status": "todo"})
	if s := status(t, asUser(t, "ana"), "POST", "/personal-tasks/1/subtasks", m{"name": "x"}); s != 404 {
		t.Errorf("Ana = %d", s)
	}
}

// --- create-and-review.test.ts (on the variants) ---

// variantUser logs in the seed user whose name starts with who.
func variantUser(t *testing.T, who string) string {
	t.Helper()
	return login(t, one[string](t, "SELECT email FROM users WHERE LOWER(name) LIKE ? ORDER BY id LIMIT 1", who+"%"))
}

func variantUserID(t *testing.T, who string) int64 {
	return one[int64](t, "SELECT id FROM users WHERE LOWER(name) LIKE ? ORDER BY id LIMIT 1", who+"%")
}

// inReview: who creates a task in tab path for assignee with a link proof,
// who sends it to review.
func inReview(t *testing.T, who, path, assignee string) int64 {
	t.Helper()
	s, raw := send(t, variantUser(t, who), "POST", path+"/tasks", m{"name": "Check it", "priority": 2, "assigneeId": variantUserID(t, assignee), "proofRule": "link"})
	if s != 201 {
		t.Fatalf("create = %d %s", s, raw)
	}
	id := int64(taskOut(t, raw)["id"].(float64))
	token := variantUser(t, assignee)
	if s := status(t, token, "PATCH", fmt.Sprintf("/tasks/%d/status", id), m{"status": "inProgress"}); s != 200 {
		t.Fatalf("start = %d", s)
	}
	if s, raw := send(t, token, "PATCH", fmt.Sprintf("/tasks/%d/status", id), m{"status": "review", "proofUrl": "https://example.com/p"}); s != 200 {
		t.Fatalf("send = %d %s", s, raw)
	}
	return id
}

func approve(t *testing.T, who string, task int64) int {
	return status(t, variantUser(t, who), "POST", fmt.Sprintf("/tasks/%d/reviews", task), m{"approve": true})
}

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

func TestWhoReviewsAProjectTaskItsCreatorEvenAsAPlainMember(t *testing.T) {
	seedVariants(t)
	task := inReview(t, "budi", fmt.Sprintf("/tabs/project/%d", idOfName(t, "projects", "tasko-web")), "rangga")
	if s := approve(t, "budi", task); s != 200 {
		t.Errorf("= %d", s)
	}
}

func TestWhoReviewsAProjectTaskThePICOrTheOwner(t *testing.T) {
	seedVariants(t)
	web := idOfName(t, "projects", "tasko-web")
	task := inReview(t, "budi", fmt.Sprintf("/tabs/project/%d", web), "rangga")
	if s := approve(t, "dimas", task); s != 403 {
		t.Errorf("a viewer = %d", s)
	}
	// Dimas made the project, but Mira owns it now: only the owner counts.
	mustExec(t, "UPDATE projects SET creator_id = ? WHERE id = ?", idOfName(t, "users", "Dimas"), web)
	if s := approve(t, "dimas", task); s != 403 {
		t.Errorf("the project creator = %d", s)
	}
	if s := approve(t, "mira", task); s != 200 {
		t.Errorf("the owner = %d", s)
	}
	other := inReview(t, "budi", fmt.Sprintf("/tabs/project/%d", web), "rangga")
	if s := approve(t, "ana", other); s != 200 {
		t.Errorf("the PIC = %d", s)
	}
}

func TestWhoReviewsADivisionTask(t *testing.T) {
	seedVariants(t)
	tech := fmt.Sprintf("/tabs/division/%d", idOfName(t, "divisions", "tech"))
	first := inReview(t, "budi", tech, "mira")
	if s := approve(t, "rangga", first); s != 403 {
		t.Errorf("a member = %d", s)
	}
	if s := approve(t, "citra", first); s != 200 {
		t.Errorf("a supervisor = %d", s)
	}
	second := inReview(t, "budi", tech, "mira")
	if s := approve(t, "budi", second); s != 200 {
		t.Errorf("the creator = %d", s)
	}
}

func TestWhoReviewsTheFirstDecisionCountsSelfReviewIsAllowed(t *testing.T) {
	seedVariants(t)
	task := inReview(t, "mira", fmt.Sprintf("/tabs/project/%d", idOfName(t, "projects", "tasko-web")), "ana")
	if s := approve(t, "ana", task); s != 200 {
		t.Errorf("Ana, PIC and assignee = %d", s)
	}
	if s := approve(t, "mira", task); s != 409 {
		t.Errorf("already decided = %d", s)
	}
}

func TestWhoReviewsEveryReviewerIsToldButNotTheSender(t *testing.T) {
	seedVariants(t)
	inReview(t, "budi", fmt.Sprintf("/tabs/project/%d", idOfName(t, "projects", "tasko-web")), "rangga")
	told := column[string](t, `SELECT u.name FROM notifications n JOIN users u ON u.id = n.notifiable_id
		WHERE n.type = 'task_review_requested' AND n.data LIKE '%Check it%' ORDER BY u.name`)
	if !slices.Equal(told, []string{"Ana", "Budi", "Mira"}) {
		t.Errorf("= %v", told)
	}
}

// --- status.test.ts ---

var link = m{"proofUrl": "https://drive.google.com/file/d/abc/view"}

func tick(t *testing.T, token, path, to string, extra m) (int, map[string]any) {
	t.Helper()
	b := m{"status": to}
	for k, v := range extra {
		b[k] = v
	}
	s, raw := call(t, "PATCH", path+"/status", token, b)
	var out map[string]any
	json.Unmarshal([]byte(raw), &out)
	return s, out
}

func TestStatusPersonalTasks(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "UPDATE personal_tasks SET status = 'done' WHERE parent_id = 1") // its sub-tasks first (0028)
	s, got := tick(t, mira, "/personal-tasks/1", "done", nil)
	if s != 200 {
		t.Fatalf("open → done = %d", s)
	}
	matches(t, got, m{"id": 1, "personal": true, "status": "done"})
	if !regexp.MustCompile(`Z$`).MatchString(fmt.Sprint(got["completedAt"])) {
		t.Errorf("completedAt = %v", got["completedAt"])
	}
	_, got = tick(t, mira, "/personal-tasks/6", "todo", nil)
	matches(t, got, m{"status": "todo", "completedAt": nil})
}

func TestStatusPersonalStartWorking(t *testing.T) {
	resetDB(t)
	_, got := tick(t, asUser(t, "mira"), "/personal-tasks/1", "inProgress", nil)
	matches(t, got, m{"status": "inProgress", "completedAt": nil})
}

func TestStatusPersonalAnythingElseIs422AndOnlyTheOwner(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	for _, c := range []struct{ path, to string }{{"/personal-tasks/3", "inProgress"}, {"/personal-tasks/6", "inProgress"}, {"/personal-tasks/1", "review"}, {"/personal-tasks/6", "done"}} {
		if s, _ := tick(t, mira, c.path, c.to, nil); s != 422 {
			t.Errorf("%s → %s = %d", c.path, c.to, s)
		}
	}
	if s, _ := tick(t, asUser(t, "ana"), "/personal-tasks/1", "done", nil); s != 404 {
		t.Errorf("Ana = %d", s)
	}
}

func TestStatusTeamOpenToDone(t *testing.T) {
	resetDB(t)
	_, got := tick(t, asUser(t, "mira"), "/tasks/1", "done", nil)
	matches(t, got, m{"id": 1, "personal": false, "status": "done"})
	if !regexp.MustCompile(`Z$`).MatchString(fmt.Sprint(got["completedAt"])) {
		t.Errorf("completedAt = %v", got["completedAt"])
	}
}

func TestStatusTeamOpenToReviewWithItsLink(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE tasks SET status = 'done' WHERE parent_id = 5") // its sub-tasks first (0028)
	mustExec(t, "UPDATE tasks SET required_proof_type = 'link' WHERE id = 5") // an Image task takes an upload (v2-A18)
	s, got := tick(t, asUser(t, "mira"), "/tasks/5", "review", m{"proofUrl": " https://drive.google.com/file/d/abc/view "})
	if s != 200 || got["status"] != "review" {
		t.Fatalf("= %d %v", s, got)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE id = 5 AND review_date IS NOT NULL"); n != 1 {
		t.Error("no review_date")
	}
	if p := one[string](t, "SELECT CONCAT_WS('|', task_id, user_id, file) FROM proofs WHERE task_id = 5"); p != "5|1|https://drive.google.com/file/d/abc/view" {
		t.Errorf("proof = %s", p)
	}
}

func TestStatusReviewWithoutAnHTTPProofLinkIs400(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "UPDATE tasks SET required_proof_type = 'link' WHERE id = 5") // an Image task takes an upload (v2-A18)
	for _, extra := range []m{{}, {"proofUrl": ""}, {"proofUrl": "not a link"}, {"proofUrl": "javascript:alert(1)"}, {"proofUrl": 5}} {
		if s, _ := tick(t, mira, "/tasks/5", "review", extra); s != 400 {
			t.Errorf("%v = %d", extra, s)
		}
	}
	if s := one[string](t, "SELECT status FROM tasks WHERE id = 5"); s != "in_progress" {
		t.Errorf("status = %s", s)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM proofs WHERE task_id = 5"); n != 0 {
		t.Errorf("%d proofs", n)
	}
}

func TestStatusARefusedMoveStoresNoProof(t *testing.T) {
	resetDB(t)
	if s, _ := tick(t, asUser(t, "mira"), "/tasks/2", "review", link); s != 422 {
		t.Errorf("no proof required = %d", s)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM proofs WHERE task_id = 2"); n != 0 {
		t.Errorf("%d proofs", n)
	}
}

func TestStatusStartWorkingSetsStartDateOnce(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	_, got := tick(t, mira, "/tasks/2", "inProgress", nil)
	matches(t, got, m{"id": 2, "status": "inProgress", "completedAt": nil})
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE id = 2 AND start_date IS NOT NULL"); n != 1 {
		t.Error("no start_date")
	}
	if s, _ := tick(t, mira, "/tasks/7", "inProgress", nil); s != 403 {
		t.Errorf("not its assignee = %d", s)
	}
}

func TestStatusDoneToWaitingClearsTheDates(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE tasks SET review_date = UTC_TIMESTAMP() WHERE id = 4")
	_, got := tick(t, asUser(t, "mira"), "/tasks/4", "waiting", nil)
	matches(t, got, m{"status": "waiting", "completedAt": nil})
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE id = 4 AND review_date IS NULL"); n != 1 {
		t.Error("review_date kept")
	}
}

func TestStatusTeamAnythingElseIs422(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	for _, c := range []struct{ path, to, why string }{
		{"/tasks/5", "done", "proof required"}, {"/tasks/2", "review", "no proof required"}, {"/tasks/12", "done", "out of review"},
		{"/tasks/12", "inProgress", "out of review"}, {"/tasks/1", "inProgress", "already in progress"}, {"/tasks/4", "inProgress", "done"},
		{"/tasks/1", "waiting", "in progress → waiting"}, {"/tasks/2", "todo", "personal-only status"},
	} {
		if s, _ := tick(t, mira, c.path, c.to, nil); s != 422 {
			t.Errorf("%s = %d", c.why, s)
		}
	}
}

func TestStatusOnlyTheAssigneeCanTickAnAssignedTask(t *testing.T) {
	resetDB(t)
	if s, _ := tick(t, asUser(t, "mira"), "/tasks/7", "done", nil); s != 403 {
		t.Errorf("Mira = %d", s)
	}
	if s, _ := tick(t, asUser(t, "ana"), "/tasks/2", "done", nil); s != 403 {
		t.Errorf("Ana = %d", s)
	}
}

func TestStatusAnyoneInTheTabCanTickAnUnassignedTask(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE tasks SET assignee_id = NULL WHERE id IN (2, 3)")
	if s, _ := tick(t, asUser(t, "ana"), "/tasks/2", "done", nil); s != 200 {
		t.Errorf("Ana = %d", s)
	}
	mustExec(t, "DELETE FROM project_members WHERE project_id = 1 AND user_id = 1")
	if s, _ := tick(t, asUser(t, "mira"), "/tasks/3", "done", nil); s != 403 {
		t.Errorf("Mira, removed = %d", s)
	}
}

func TestStatusNotEvenTheAssigneeOnceRemovedOrArchived(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "DELETE FROM project_members WHERE project_id = 1 AND user_id = 1")
	if s, _ := tick(t, mira, "/tasks/2", "done", nil); s != 403 {
		t.Errorf("removed = %d", s)
	}
	mustExec(t, "UPDATE projects SET status = 'archived' WHERE id = 2")
	if s, _ := tick(t, mira, "/tasks/5", "review", link); s != 403 {
		t.Errorf("archived = %d", s)
	}
}

func TestStatusRejectsAnUnknownStatusAndAnUnknownTask(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	for _, c := range []struct {
		path, to string
		want     int
	}{{"/tasks/1", "in_progress", 400}, {"/tasks/999", "done", 404}, {"/tasks/1", "constructor", 400}} {
		if s, _ := tick(t, mira, c.path, c.to, nil); s != c.want {
			t.Errorf("%s %s = %d", c.path, c.to, s)
		}
	}
	if s := status(t, mira, "PATCH", "/tasks/1/status", json.RawMessage("null")); s != 400 {
		t.Errorf("null body = %d", s)
	}
}
