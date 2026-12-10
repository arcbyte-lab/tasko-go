package main

import (
	"fmt"
	"slices"
	"testing"
)

// Ported from tasko-cloudflare: subtasks.test.ts.

func TestSubtasksAddByTheParentsEditors(t *testing.T) {
	resetDB(t)
	mira, ana := asUser(t, "mira"), asUser(t, "ana")
	s, raw := send(t, mira, "POST", "/tasks/5/subtasks", m{"name": "Check Safari 17"})
	if s != 201 {
		t.Fatalf("= %d %s", s, raw)
	}
	matches(t, taskOut(t, raw), m{"name": "Check Safari 17", "parentId": 5, "assigneeId": 1, "status": "waiting"})
	_, raw = send(t, ana, "POST", "/tasks/5/subtasks", m{"name": "Ask QA", "assigneeId": 3})
	matches(t, taskOut(t, raw), m{"assigneeId": 3})
	if s := status(t, asUser(t, "budi"), "POST", "/tasks/5/subtasks", m{"name": "x"}); s != 403 {
		t.Errorf("not an editor = %d", s)
	}
	mustExec(t, "DELETE FROM project_members WHERE project_id = 2 AND user_id = 7")
	if s := status(t, mira, "POST", "/tasks/5/subtasks", m{"name": "x", "assigneeId": 7}); s != 422 {
		t.Errorf("outsider = %d", s)
	}
}

func TestSubtasksRenameAndReassignNotifyingTheNewAssignee(t *testing.T) {
	resetDB(t)
	s, raw := send(t, asUser(t, "ana"), "PATCH", "/tasks/5/subtasks/21", m{"name": "Keep the return URL", "assigneeId": 3})
	if s != 200 {
		t.Fatalf("= %d %s", s, raw)
	}
	matches(t, taskOut(t, raw), m{"id": 21, "name": "Keep the return URL", "assigneeId": 3})
	if n := one[int64](t, "SELECT notifiable_id FROM notifications WHERE type = 'task_assigned' ORDER BY seq DESC LIMIT 1"); n != 3 {
		t.Errorf("told %d", n)
	}
	if a := one[string](t, "SELECT action FROM activity_logs ORDER BY id DESC LIMIT 1"); a != "subtask.changed" {
		t.Errorf("logged %s", a)
	}
}

func TestSubtasksEditRefusals(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	if s := status(t, asUser(t, "budi"), "PATCH", "/tasks/5/subtasks/21", m{"name": "x"}); s != 403 {
		t.Errorf("non-editor = %d", s)
	}
	if s := status(t, mira, "PATCH", "/tasks/6/subtasks/21", m{"name": "x"}); s != 404 {
		t.Errorf("another task's = %d", s)
	}
	if s := status(t, mira, "PATCH", "/tasks/5/subtasks/21", m{}); s != 400 {
		t.Errorf("nothing = %d", s)
	}
}

func TestSubtasksDeleteArchivesIt(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	if s := status(t, asUser(t, "budi"), "DELETE", "/tasks/5/subtasks/21", nil); s != 403 {
		t.Errorf("non-editor = %d", s)
	}
	if s := status(t, mira, "DELETE", "/tasks/5/subtasks/21", nil); s != 204 {
		t.Errorf("= %d", s)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE id = 21 AND cancelled_date IS NOT NULL"); n != 1 {
		t.Error("not archived")
	}
	ids := names(detailOf(t, mira, "/tasks/5").Subtasks, func(x task) string { return fmt.Sprint(x.ID) })
	if !slices.Equal(ids, []string{"20", "22"}) {
		t.Errorf("detail = %v", ids)
	}
	if s := status(t, mira, "DELETE", "/tasks/5/subtasks/21", nil); s != 404 {
		t.Errorf("again = %d", s)
	}
	send(t, mira, "DELETE", "/tasks/5/subtasks/22", nil)
	// Task 5 asks for an image; a link reaches review without an upload (v2-A18).
	mustExec(t, "UPDATE tasks SET required_proof_type = 'link' WHERE id = 5")
	if s := status(t, mira, "PATCH", "/tasks/5/status", m{"status": "review", "proofUrl": "https://example.com/p"}); s != 200 {
		t.Errorf("no longer held back = %d", s)
	}
}

func TestSubtasksTick(t *testing.T) {
	resetDB(t)
	mira, ana, budi := asUser(t, "mira"), asUser(t, "ana"), asUser(t, "budi")
	if s, got := tick(t, mira, "/tasks/21", "done", nil); s != 200 || got["status"] != "done" {
		t.Errorf("its assignee = %d %v", s, got)
	}
	mustExec(t, "UPDATE tasks SET status = 'waiting', assignee_id = 3 WHERE id = 21") // Budi's sub-task now
	if s, _ := tick(t, ana, "/tasks/21", "done", nil); s != 200 {
		t.Errorf("the parent's creator and reviewer = %d", s)
	}
	mustExec(t, "UPDATE tasks SET assignee_id = 4 WHERE id = 22") // Citra's
	if s, _ := tick(t, budi, "/tasks/22", "done", nil); s != 403 {
		t.Errorf("another member = %d", s)
	}
}

func TestSubtasksFollowTheFullTaskRules(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "UPDATE tasks SET required_proof_type = 'link' WHERE id = 21")
	if s, _ := tick(t, mira, "/tasks/21", "done", nil); s != 422 {
		t.Errorf("done = %d", s)
	}
	if s, _ := tick(t, mira, "/tasks/21", "review", m{"proofUrl": "https://example.com/p"}); s != 200 {
		t.Errorf("review = %d", s)
	}
}

func TestSubtasksTheParentGate(t *testing.T) {
	resetDB(t)
	mira, ana := asUser(t, "mira"), asUser(t, "ana")
	// Task 5 asks for an image; a link reaches review without an upload (v2-A18).
	mustExec(t, "UPDATE tasks SET required_proof_type = 'link' WHERE id = 5")
	review := m{"status": "review", "proofUrl": "https://example.com/p"}
	if s, raw := send(t, mira, "PATCH", "/tasks/5/status", review); s != 409 || raw != "Finish its sub-tasks first" {
		t.Errorf("blocked = %d %q", s, raw)
	}
	mustExec(t, "UPDATE tasks SET status = 'review' WHERE id = 5")
	if s := status(t, ana, "POST", "/tasks/5/reviews", m{"approve": true}); s != 409 {
		t.Errorf("approve = %d", s)
	}
	if s := status(t, ana, "POST", "/tasks/5/reviews", m{"approve": false, "reason": "not yet"}); s != 200 {
		t.Errorf("reject = %d", s)
	}
	mustExec(t, "UPDATE tasks SET status = 'done' WHERE parent_id = 5")
	if s := status(t, mira, "PATCH", "/tasks/5/status", review); s != 200 {
		t.Errorf("once done = %d", s)
	}
	// Personal tasks too.
	for _, c := range []struct {
		path string
		want int
	}{{"/personal-tasks/1/status", 409}, {"/personal-tasks/8/status", 200}, {"/personal-tasks/1/status", 200}} {
		if s := status(t, mira, "PATCH", c.path, m{"status": "done"}); s != c.want {
			t.Errorf("%s = %d, want %d", c.path, s, c.want)
		}
	}
}

func TestSubtasksOfACancelledProjectAreRefused(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "UPDATE projects SET status = 'cancelled' WHERE id = 2")
	for _, c := range []struct {
		method, path string
		body         any
	}{{"POST", "/tasks/5/subtasks", m{"name": "x"}}, {"PATCH", "/tasks/5/subtasks/21", m{"name": "x"}}, {"DELETE", "/tasks/5/subtasks/21", nil}, {"PATCH", "/tasks/21/status", m{"status": "done"}}} {
		if s := status(t, mira, c.method, c.path, c.body); s != 409 {
			t.Errorf("%s %s = %d", c.method, c.path, s)
		}
	}
}

func TestSubtasksPersonalRenameAndDelete(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	_, raw := send(t, mira, "PATCH", "/personal-tasks/1/subtasks/8", m{"name": "Point DNS at Cloudflare"})
	matches(t, taskOut(t, raw), m{"id": 8, "name": "Point DNS at Cloudflare"})
	if s := status(t, asUser(t, "ana"), "PATCH", "/personal-tasks/1/subtasks/8", m{"name": "x"}); s != 404 {
		t.Errorf("Ana = %d", s)
	}
	if s := status(t, mira, "DELETE", "/personal-tasks/1/subtasks/8", nil); s != 204 {
		t.Errorf("delete = %d", s)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM personal_tasks WHERE id = 8"); n != 0 {
		t.Error("still there")
	}
	if s := status(t, mira, "DELETE", "/personal-tasks/2/subtasks/7", nil); s != 404 {
		t.Errorf("another's = %d", s)
	}
}

func TestSubtasksOnTheDetail(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE tasks SET required_proof_type = 'image', assignee_id = 3 WHERE id = 22")
	got := detailOf(t, asUser(t, "mira"), "/tasks/5").Subtasks
	want := [][3]any{{int64(20), "done", int64(1)}, {int64(21), "waiting", int64(1)}, {int64(22), "waiting", int64(3)}}
	for i, w := range want {
		if got[i].ID != w[0] || got[i].Status != w[1] || *got[i].AssigneeID != w[2] {
			t.Errorf("%d = %+v", i, got[i])
		}
	}
	if got[0].RequiredProofType != nil || *got[2].RequiredProofType != "image" {
		t.Error("proof rules")
	}
}

// --- detail.test.ts ---

// From tasks.test.ts.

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
