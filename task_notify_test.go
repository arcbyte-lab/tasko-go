package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"testing"
)

// Ported from tasko-cloudflare: notifications.test.ts's producers.

type noteRow struct {
	kind     string
	to       int64
	data     map[string]any
	dataJSON string
}

func noteRows(t *testing.T) []noteRow {
	t.Helper()
	rows, err := testDB.Query("SELECT type, notifiable_id, data FROM notifications ORDER BY seq")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []noteRow
	for rows.Next() {
		var r noteRow
		rows.Scan(&r.kind, &r.to, &r.dataJSON)
		json.Unmarshal([]byte(r.dataJSON), &r.data)
		out = append(out, r)
	}
	return out
}

func TestProducersAssigningANewTaskToSomeoneElseNotifiesThem(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	_, raw := send(t, mira, "POST", "/tabs/project/1/tasks", m{"name": "Ship beta", "priority": 2, "assigneeId": 3})
	id := taskOut(t, raw)["id"]
	send(t, mira, "POST", "/tabs/project/1/tasks", m{"name": "Mine", "priority": 2, "assigneeId": 1})
	rows := noteRows(t)
	if len(rows) != 1 || rows[0].kind != "task_assigned" || rows[0].to != 3 || fmt.Sprint(rows[0].data) != fmt.Sprint(map[string]any{"taskId": id, "taskName": "Ship beta", "actorId": 1.0}) {
		t.Errorf("= %+v", rows)
	}
	n := bell(t, asUser(t, "budi"))[0]
	if n.Text != "Mira assigned you Ship beta" || *n.Actor != (person{1, "Mira", nil}) || n.ReadAt != nil || !regexp.MustCompile(`^[0-9a-f-]{36}$`).MatchString(n.ID) {
		t.Errorf("bell = %+v", n)
	}
}

func TestProducersReassigningOnEditNotifiesTheNewAssigneeOnce(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	send(t, ana, "PATCH", "/tasks/2", m{"assigneeId": 4})
	send(t, ana, "PATCH", "/tasks/2", m{"assigneeId": 4, "name": "Port theme tokens again"})
	rows := noteRows(t)
	if len(rows) != 1 || rows[0].kind != "task_assigned" || rows[0].to != 4 || rows[0].data["actorId"] != 2.0 {
		t.Errorf("= %+v", rows)
	}
}

func TestProducersSendingToReviewNotifiesEveryReviewerButTheActor(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "UPDATE tasks SET status = 'done' WHERE parent_id IN (5, 23)")
	// Task 5 asks for an image; a link reaches review without an upload (v2-A18).
	mustExec(t, "UPDATE tasks SET required_proof_type = 'link' WHERE id = 5")
	send(t, mira, "PATCH", "/tasks/5/status", m{"status": "review", "proofUrl": "https://example.com/p"})
	rows := noteRows(t)
	if len(rows) != 1 || rows[0].kind != "task_review_requested" || rows[0].to != 2 || rows[0].data["taskId"] != 5.0 {
		t.Errorf("= %+v", rows)
	}
	if got := bell(t, asUser(t, "ana"))[0].Text; got != "Mira sent Fix login redirect for review" {
		t.Errorf("bell = %s", got)
	}
	mustExec(t, "UPDATE tasks SET required_proof_type = 'file' WHERE id = 23")
	mustExec(t, "UPDATE division_members SET role_type = 'supervisor' WHERE user_id = 4")
	mustExec(t, "UPDATE tasks SET required_proof_type = 'link' WHERE id = 23")
	send(t, mira, "PATCH", "/tasks/23/status", m{"status": "review", "proofUrl": "https://example.com/p"})
	var to []int64
	for _, r := range noteRows(t)[1:] {
		to = append(to, r.to)
	}
	slices.Sort(to)
	if !slices.Equal(to, []int64{2, 4}) {
		t.Errorf("division task told %v", to)
	}
}

func TestProducersAnAuthorWhoLeftIsNoLongerAReviewer(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE tasks SET status = 'done' WHERE parent_id = 5")
	mustExec(t, "UPDATE tasks SET assignee_id = 3, required_proof_type = 'link' WHERE id = 5")
	mustExec(t, "DELETE FROM project_members WHERE project_id = 2 AND user_id = 1")
	if s := status(t, asUser(t, "budi"), "PATCH", "/tasks/5/status", m{"status": "review", "proofUrl": "https://example.com/p"}); s != 200 {
		t.Fatalf("= %d", s)
	}
	if rows := noteRows(t); len(rows) != 1 || rows[0].to != 2 {
		t.Errorf("= %+v", rows)
	}
}

func TestProducersAReviewDecisionNotifiesTheAssignee(t *testing.T) {
	resetDB(t)
	send(t, asUser(t, "ana"), "POST", "/tasks/7/reviews", m{"approve": false, "reason": "Needs tests"})
	rows := noteRows(t)
	if len(rows) != 1 || rows[0].kind != "task_reviewed" || rows[0].to != 3 ||
		fmt.Sprint(rows[0].data) != fmt.Sprint(map[string]any{"taskId": 7.0, "taskName": "Review PR #42", "actorId": 2.0, "approved": false}) {
		t.Errorf("= %+v", rows)
	}
	if got := bell(t, asUser(t, "budi"))[0].Text; got != "Ana rejected Review PR #42" {
		t.Errorf("bell = %s", got)
	}
	send(t, asUser(t, "mira"), "POST", "/tasks/12/reviews", m{"approve": true}) // her own task: nobody to tell
	if n := len(noteRows(t)); n != 1 {
		t.Errorf("%d rows", n)
	}
}

func TestProducersANewSubtaskNotifiesTheAssigneeItInherits(t *testing.T) {
	resetDB(t)
	send(t, asUser(t, "mira"), "POST", "/tasks/7/subtasks", m{"name": "Check CI"})
	if rows := noteRows(t); len(rows) != 1 || rows[0].kind != "task_assigned" || rows[0].to != 3 || rows[0].data["taskName"] != "Check CI" {
		t.Errorf("= %+v", rows)
	}
}

func TestProducersAFailedNotificationWriteDoesNotFailTheChange(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	mustExec(t, "RENAME TABLE notifications TO notifications_off")
	s := status(t, ana, "POST", "/tabs/project/1/tasks", m{"name": "Ship beta", "priority": 2, "assigneeId": 3})
	mustExec(t, "RENAME TABLE notifications_off TO notifications")
	if s != 201 {
		t.Errorf("= %d", s)
	}
	if n := len(noteRows(t)); n != 0 {
		t.Errorf("%d rows", n)
	}
}

func TestProducersA409ReviewWritesNothing(t *testing.T) {
	resetDB(t)
	send(t, asUser(t, "mira"), "POST", "/tasks/7/reviews", m{"approve": true})
	send(t, asUser(t, "ana"), "POST", "/tasks/7/reviews", m{"approve": true})
	if n := len(noteRows(t)); n != 1 {
		t.Errorf("%d rows", n)
	}
}

// --- moved here: activity.test.ts's task cases (Ana acts unless noted) ---
