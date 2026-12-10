package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Ported from tasko-cloudflare: activity.test.ts's task cases.

func actionsAndChanges(t *testing.T) []string {
	var out []string
	for _, r := range activityLogs(t) {
		out = append(out, r.Action+" "+fmt.Sprint(deref(r.TargetUserID))+" "+fmt.Sprint(deref(r.Changes)))
	}
	return out
}

func TestActivityTaskCreated(t *testing.T) {
	resetDB(t)
	_, raw := send(t, asUser(t, "ana"), "POST", "/tabs/project/1/tasks", m{"name": "Ship beta", "priority": 4, "assigneeId": 3})
	id := int64(taskOut(t, raw)["id"].(float64))
	logs := activityLogs(t)
	if len(logs) != 1 {
		t.Fatalf("%d rows", len(logs))
	}
	r := logs[0]
	if r.ActorID != 2 || r.ActorName != "Ana" || r.Action != "task.created" || r.SubjectType != "task" || r.SubjectID != id || r.SubjectLabel != "Ship beta" ||
		r.DivisionID != 1 || *r.ProjectID != 1 || *r.TargetUserID != 3 || *r.Changes != `{"name":"Ship beta","priority":4,"assigneeId":3}` {
		t.Errorf("= %+v %v", r, deref(r.Changes))
	}
}

func TestActivityEditOneRowPerChangedField(t *testing.T) {
	resetDB(t)
	send(t, asUser(t, "ana"), "PATCH", "/tasks/1", m{"name": "Set up CI/CD", "priority": 4, "description": "GitHub Actions"})
	want := []string{
		`task.renamed <nil> {"name":["Set up CI","Set up CI/CD"]}`,
		`task.description_changed <nil> {"description":[null,"GitHub Actions"]}`,
		`task.priority_changed <nil> {"priority":[3,4]}`,
	}
	if got := actionsAndChanges(t); !slices.Equal(got, want) {
		t.Errorf("= %v", got)
	}
	for _, r := range activityLogs(t) {
		if r.SubjectLabel != "Set up CI/CD" {
			t.Errorf("label = %s", r.SubjectLabel)
		}
	}
}

func TestActivityEditNoRowWhenNothingChanged(t *testing.T) {
	resetDB(t)
	if s := status(t, asUser(t, "ana"), "PATCH", "/tasks/1", m{"name": "Set up CI", "priority": 3, "description": nil, "assigneeId": 1}); s != 200 {
		t.Errorf("= %d", s)
	}
	if got := actionsAndChanges(t); len(got) != 0 {
		t.Errorf("= %v", got)
	}
}

func TestActivityEditADueDateAsISODates(t *testing.T) {
	resetDB(t)
	send(t, asUser(t, "ana"), "PATCH", "/tasks/23", m{"dueDate": "2026-12-01T02:00:00Z"})
	r := activityLogs(t)[0]
	var c struct{ DueDate []*string }
	json.Unmarshal([]byte(*r.Changes), &c)
	if r.Action != "task.due_changed" || *c.DueDate[1] != "2026-12-01T02:00:00Z" || !strings.HasSuffix(*c.DueDate[0], "Z") {
		t.Errorf("= %s %s", r.Action, *r.Changes)
	}
}

func TestActivityAReassignmentLogsBothPeople(t *testing.T) {
	resetDB(t)
	send(t, asUser(t, "ana"), "PATCH", "/tasks/1", m{"assigneeId": 3})
	want := []string{
		`task.unassigned 1 {"assigneeId":[1,3],"assigneeName":"Mira"}`,
		`task.assigned 3 {"assigneeId":[1,3],"assigneeName":"Budi"}`,
	}
	if got := actionsAndChanges(t); !slices.Equal(got, want) {
		t.Errorf("= %v", got)
	}
}

func TestActivityARefusedEditWritesNothing(t *testing.T) {
	resetDB(t)
	if s := status(t, asUser(t, "mira"), "PATCH", "/tasks/1", m{"assigneeId": 3}); s != 403 {
		t.Errorf("= %d", s)
	}
	if got := actionsAndChanges(t); len(got) != 0 {
		t.Errorf("= %v", got)
	}
}

func TestActivityASubtaskIsLoggedOnItsParent(t *testing.T) {
	resetDB(t)
	send(t, asUser(t, "ana"), "POST", "/tasks/1/subtasks", m{"name": "Cache deps"})
	r := activityLogs(t)
	if len(r) != 1 || r[0].Action != "subtask.added" || r[0].SubjectID != 1 || r[0].SubjectLabel != "Set up CI" || *r[0].Changes != `{"subtask":"Cache deps"}` {
		t.Errorf("= %+v", r)
	}
}

func TestActivityACommentTargetsTheAssigneeUnlessTheyWroteIt(t *testing.T) {
	resetDB(t)
	send(t, asUser(t, "ana"), "POST", "/tasks/1/comments", m{"body": "Use the shared runner"})
	send(t, asUser(t, "mira"), "POST", "/tasks/1/comments", m{"body": "OK"})
	var got []string
	for _, r := range activityLogs(t) {
		got = append(got, fmt.Sprint(r.ActorID, " ", deref(r.TargetUserID), " ", *r.Changes))
	}
	if !slices.Equal(got, []string{`2 1 {"body":"Use the shared runner"}`, `1 <nil> {"body":"OK"}`}) {
		t.Errorf("= %v", got)
	}
}

func TestActivityADeadlineRequestOnce(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	ask := func() int {
		return status(t, mira, "POST", "/tasks/1/deadline-requests", m{"newDue": "2030-01-01", "reason": "runner quota"})
	}
	if s := ask(); s != 204 {
		t.Errorf("first = %d", s)
	}
	if s := ask(); s != 409 {
		t.Errorf("second = %d", s)
	}
	rows := activityLogs(t)
	var c struct {
		DueDate []*string
		Reason  string
	}
	json.Unmarshal([]byte(*rows[0].Changes), &c)
	if len(rows) != 1 || rows[0].Action != "deadline.requested" || rows[0].ActorID != 1 || c.Reason != "runner quota" || *c.DueDate[1] != "2030-01-01T00:00:00Z" {
		t.Errorf("= %+v %s", rows, deref(rows[0].Changes))
	}
}

func TestActivityPrivateTasksWriteNothing(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	_, raw := send(t, mira, "POST", "/tabs/private/0/tasks", m{"name": "Call mum", "priority": 2})
	id := taskOut(t, raw)["id"]
	send(t, mira, "PATCH", fmt.Sprintf("/personal-tasks/%v", id), m{"name": "Call mum tonight"})
	send(t, mira, "POST", fmt.Sprintf("/personal-tasks/%v/subtasks", id), m{"name": "Buy flowers"})
	if got := actionsAndChanges(t); len(got) != 0 {
		t.Errorf("= %v", got)
	}
}

func TestActivityStartDoneAndReopen(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	for _, s := range []string{"inProgress", "done", "waiting"} {
		tick(t, mira, "/tasks/2", s, nil)
	}
	want := []string{
		`task.started <nil> {"status":["waiting","in_progress"]}`,
		`task.completed <nil> {"status":["in_progress","done"]}`,
		`task.reopened <nil> {"status":["done","waiting"]}`,
	}
	if got := actionsAndChanges(t); !slices.Equal(got, want) {
		t.Errorf("= %v", got)
	}
}

func TestActivitySentToReviewWithTheProofLink(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE tasks SET required_proof_type = 'link' WHERE id = 1")
	tick(t, asUser(t, "mira"), "/tasks/1", "review", m{"proofUrl": "https://drive.example/ci.png"})
	if got := actionsAndChanges(t); !slices.Equal(got, []string{`task.sent_to_review <nil> {"status":["in_progress","review"],"proofUrl":"https://drive.example/ci.png"}`}) {
		t.Errorf("= %v", got)
	}
}

func TestActivityARefusedMoveWritesNothing(t *testing.T) {
	resetDB(t)
	if s, _ := tick(t, asUser(t, "mira"), "/tasks/4", "inProgress", nil); s != 422 {
		t.Errorf("= %d", s)
	}
	if got := actionsAndChanges(t); len(got) != 0 {
		t.Errorf("= %v", got)
	}
}

func TestActivityApproveAndRejectTargetTheAssignee(t *testing.T) {
	resetDB(t)
	mira, ana := asUser(t, "mira"), asUser(t, "ana")
	send(t, mira, "POST", "/tasks/7/reviews", m{"approve": false, "reason": " blurry "})
	send(t, ana, "POST", "/tasks/12/reviews", m{"approve": true})
	if s := status(t, mira, "POST", "/tasks/12/reviews", m{"approve": true}); s != 409 {
		t.Errorf("second = %d", s)
	}
	var got []string
	for _, r := range activityLogs(t) {
		got = append(got, fmt.Sprint(r.Action, " ", r.ActorID, " ", deref(r.TargetUserID), " ", *r.Changes))
	}
	want := []string{`task.rejected 1 3 {"status":["review","in_progress"],"reason":"blurry"}`, `task.approved 2 1 {"status":["review","done"]}`}
	if !slices.Equal(got, want) {
		t.Errorf("= %v", got)
	}
}

// --- moved here: cases.test.ts, tabs-cancelled.test.ts, project-clone-cancel.test.ts ---
