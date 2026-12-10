package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"testing"
)

// Ported from tasko-cloudflare: status.test.ts.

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
	mustExec(t, "UPDATE tasks SET status = 'done' WHERE parent_id = 5")       // its sub-tasks first (0028)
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
