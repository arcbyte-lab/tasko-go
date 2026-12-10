package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// --- members.test.ts (project 2, tasko-web: Mira the only owner, Ana PIC,
// Budi and 4-7 members) ---

func insertLina(t *testing.T, active int) int64 {
	t.Helper()
	res, err := testDB.Exec("INSERT INTO users (name, email, password, is_active) VALUES ('Lina', 'lina@example.com', 'x', ?)", active)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func addMember(t *testing.T, token string, b any) (int, string) {
	return call(t, "POST", "/projects/2/members", token, b)
}

func setRole(t *testing.T, token string, userID int64, role string) (int, string) {
	return call(t, "PATCH", fmt.Sprintf("/projects/2/members/%d", userID), token, map[string]any{"role": role})
}

func removeMember(t *testing.T, token string, userID int64) int {
	s, _ := call(t, "DELETE", fmt.Sprintf("/projects/2/members/%d", userID), token, nil)
	return s
}

func TestMembersAManagerAddsSomeoneDirectlyWhoIsTold(t *testing.T) {
	resetDB(t)
	lina := insertLina(t, 1)
	s, raw := addMember(t, asUser(t, "ana"), map[string]any{"userId": lina})
	if want := fmt.Sprintf(`{"user":{"id":%d,"name":"Lina"},"role":"member"}`, lina); s != 201 || raw != want {
		t.Errorf("= %d %s", s, raw)
	}
	if row := one[string](t, "SELECT CONCAT_WS('|', role, invited_by) FROM project_members WHERE project_id = 2 AND user_id = ?", lina); row != "member|2" {
		t.Errorf("row = %s", row)
	}
	if kind := one[string](t, "SELECT type FROM notifications WHERE notifiable_id = ?", lina); kind != "project_member_added" {
		t.Errorf("type = %s", kind)
	}
	data := decode[map[string]any](t, one[string](t, "SELECT data FROM notifications WHERE notifiable_id = ?", lina))
	if fmt.Sprint(data) != fmt.Sprint(map[string]any{"projectId": 2.0, "projectName": "tasko-web", "actorId": 2.0}) {
		t.Errorf("data = %v", data)
	}
}

func TestMembersRefusals(t *testing.T) {
	resetDB(t)
	lina := insertLina(t, 1)
	mira, ana, budi := asUser(t, "mira"), asUser(t, "ana"), asUser(t, "budi")
	for _, c := range []struct {
		token string
		body  map[string]any
		want  int
	}{
		{budi, map[string]any{"userId": lina}, 403},
		{ana, map[string]any{"userId": lina, "role": "owner"}, 403},
		{mira, map[string]any{"userId": 3}, 409},
		{mira, map[string]any{"userId": 999}, 404},
		{mira, map[string]any{"userId": lina, "role": "boss"}, 400},
		{mira, map[string]any{"userId": "x"}, 400},
		// Nobody adds a second owner: ownership moves by handover (0023).
		{mira, map[string]any{"userId": lina, "role": "owner"}, 422},
	} {
		if s, _ := addMember(t, c.token, c.body); s != c.want {
			t.Errorf("%v = %d, want %d", c.body, s, c.want)
		}
	}
	mustExec(t, "UPDATE users SET is_active = 0 WHERE id = ?", lina)
	if s, _ := addMember(t, mira, map[string]any{"userId": lina}); s != 422 {
		t.Errorf("inactive = %d", s)
	}
}

func TestMembersChangeRolesOnlyAnOwnerTouchesTheOwnerRole(t *testing.T) {
	resetDB(t)
	mira, ana, budi := asUser(t, "mira"), asUser(t, "ana"), asUser(t, "budi")
	if s, raw := setRole(t, ana, 3, "viewer"); s != 200 || raw != `{"user":{"id":3,"name":"Budi"},"role":"viewer"}` {
		t.Errorf("= %d %s", s, raw)
	}
	for _, c := range []struct {
		token string
		user  int64
		role  string
		want  int
	}{
		{budi, 4, "viewer", 403}, {ana, 1, "member", 403}, {ana, 3, "owner", 403}, {mira, 999, "member", 404}, {mira, 1, "member", 422}, {mira, 3, "boss", 400},
	} {
		if s, _ := setRole(t, c.token, c.user, c.role); s != c.want {
			t.Errorf("%d → %s = %d, want %d", c.user, c.role, s, c.want)
		}
	}
}

func projectRoles123(t *testing.T) string {
	return strings.Join(column[string](t, "SELECT CONCAT(user_id, '=', role) FROM project_members WHERE project_id = 2 AND user_id IN (1, 2, 3) ORDER BY user_id"), " ")
}

func TestMembersMakingSomeoneOwnerHandsItOver(t *testing.T) {
	resetDB(t)
	mira, ana := asUser(t, "mira"), asUser(t, "ana")
	if s, raw := setRole(t, mira, 2, "owner"); s != 200 || raw != `{"user":{"id":2,"name":"Ana"},"role":"owner"}` {
		t.Errorf("= %d %s", s, raw)
	}
	if got := projectRoles123(t); got != "1=member 2=owner 3=member" {
		t.Errorf("roles = %s", got)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM project_members WHERE project_id = 2 AND role = 'owner'"); n != 1 {
		t.Errorf("%d owners", n)
	}
	got := column[string](t, "SELECT JSON_EXTRACT(changes, '$.role') FROM activity_logs WHERE action = 'member.role_changed' ORDER BY id")
	if !slices.Equal(got, []string{`["person-in-charge", "owner"]`, `["owner", "member"]`}) {
		t.Errorf("logs = %v", got)
	}
	// Mira is a plain member now; Ana's own row is locked.
	if s, _ := setRole(t, mira, 3, "viewer"); s != 403 {
		t.Errorf("Mira = %d", s)
	}
	if s, _ := setRole(t, ana, 2, "member"); s != 422 {
		t.Errorf("Ana stepping down = %d", s)
	}
	if s := removeMember(t, ana, 2); s != 422 {
		t.Errorf("Ana leaving = %d", s)
	}
}

func TestMembersAPICCannotHandOverAndTheIndexRefusesASecondOwner(t *testing.T) {
	resetDB(t)
	if s, _ := setRole(t, asUser(t, "ana"), 3, "owner"); s != 403 {
		t.Errorf("= %d", s)
	}
	if _, err := testDB.Exec("UPDATE project_members SET role = 'owner' WHERE project_id = 2 AND user_id = 3"); err == nil {
		t.Error("the index took a second owner")
	}
}

func TestMembersRemoveAndLeave(t *testing.T) {
	resetDB(t)
	mira, ana, budi := asUser(t, "mira"), asUser(t, "ana"), asUser(t, "budi")
	for _, c := range []struct {
		token string
		user  int64
		want  int
	}{{budi, 2, 403}, {ana, 1, 403}, {mira, 999, 404}, {ana, 3, 204}} {
		if s := removeMember(t, c.token, c.user); s != c.want {
			t.Errorf("remove %d = %d, want %d", c.user, s, c.want)
		}
	}
	if s, _ := call(t, "GET", "/tabs/project/2/tasks", budi, nil); s != 403 {
		t.Errorf("Budi's tab after = %d", s)
	}
}

func TestMembersAnyoneCanLeaveExceptTheLastOwner(t *testing.T) {
	resetDB(t)
	if s := removeMember(t, asUser(t, "budi"), 3); s != 204 {
		t.Errorf("Budi = %d", s)
	}
	if s := removeMember(t, asUser(t, "mira"), 1); s != 422 {
		t.Errorf("Mira = %d", s)
	}
}

func TestMembersWhoLeaveLoseTheirOpenTasks(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	setRole(t, mira, 2, "owner")
	if s := removeMember(t, mira, 1); s != 204 {
		t.Fatalf("leave = %d", s)
	}
	assignee := func(id int) string {
		return one[string](t, "SELECT IFNULL(assignee_id, 'null') FROM tasks WHERE id = ?", id)
	}
	for id, want := range map[int]string{6: "null", 11: "null", 12: "1", 17: "1", 1: "1"} { // waiting, in progress, review, done, another project
		if got := assignee(id); got != want {
			t.Errorf("task %d's assignee = %s, want %s", id, got, want)
		}
	}
}

func TestMembersARefusedRemovalUnassignsNothing(t *testing.T) {
	resetDB(t)
	if s := removeMember(t, asUser(t, "mira"), 1); s != 422 {
		t.Errorf("= %d", s)
	}
	if a := one[int](t, "SELECT assignee_id FROM tasks WHERE id = 6"); a != 1 {
		t.Errorf("assignee = %d", a)
	}
}

// --- activity.test.ts: projects and members (Ana acts unless noted) ---

type logRowOut struct {
	ActorID      int64
	ActorName    string
	Action       string
	SubjectType  string
	SubjectID    int64
	SubjectLabel string
	DivisionID   int64
	ProjectID    *int64
	TargetUserID *int64
	Changes      *string
}

func activityLogs(t *testing.T) []logRowOut {
	t.Helper()
	rows, err := testDB.Query(`SELECT actor_id, actor_name, action, subject_type, subject_id, subject_label, division_id, project_id, target_user_id, changes
		FROM activity_logs ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []logRowOut
	for rows.Next() {
		var r logRowOut
		if err := rows.Scan(&r.ActorID, &r.ActorName, &r.Action, &r.SubjectType, &r.SubjectID, &r.SubjectLabel, &r.DivisionID, &r.ProjectID, &r.TargetUserID, &r.Changes); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestActivityANewProjectIsTheSubjectAndTheProjectOfItsRow(t *testing.T) {
	resetDB(t)
	_, raw := createProject(t, asUser(t, "ana"), map[string]any{"divisionId": 1, "name": "Stock Opname Q4", "dueDate": "2026-12-20"})
	id := int64(decode[map[string]any](t, raw)["id"].(float64))
	logs := activityLogs(t)
	if len(logs) != 1 {
		t.Fatalf("%d rows", len(logs))
	}
	r := logs[0]
	if r.ActorID != 2 || r.ActorName != "Ana" || r.Action != "project.created" || r.SubjectType != "project" || r.SubjectID != id ||
		r.SubjectLabel != "Stock Opname Q4" || r.DivisionID != 1 || *r.ProjectID != id || r.TargetUserID != nil || *r.Changes != `{"dueDate":"2026-12-20"}` {
		t.Errorf("= %+v %v", r, deref(r.Changes))
	}
}

func TestActivityAddedGivenARoleAndANoOpRoleChangeWritesNothing(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "INSERT INTO users (id, name, email, password) VALUES (8, 'Gita', 'gita@arcbyte.dev', '!')")
	addMember(t, mira, map[string]any{"userId": 8})
	if s, _ := addMember(t, mira, map[string]any{"userId": 8}); s != 409 {
		t.Errorf("again = %d", s)
	}
	setRole(t, mira, 3, "person-in-charge")
	setRole(t, mira, 3, "person-in-charge")
	var got []string
	for _, r := range activityLogs(t) {
		got = append(got, fmt.Sprint(r.Action, " ", r.SubjectType, " ", r.SubjectLabel, " ", deref(r.ProjectID), " ", deref(r.TargetUserID), " ", deref(r.Changes)))
	}
	want := []string{`member.added member Gita 2 8 {"role":"member"}`, `member.role_changed member Budi 2 3 {"role":["member","person-in-charge"]}`}
	if !slices.Equal(got, want) {
		t.Errorf("= %v", got)
	}
}

func TestActivityRemovedListsTheUnassignedTasksAndEachLogsItsOwn(t *testing.T) {
	resetDB(t)
	ids := column[int64](t, "SELECT id FROM tasks WHERE project_id = 1 AND assignee_id = 1 AND status IN ('todo', 'waiting', 'in_progress') ORDER BY id")
	if len(ids) == 0 {
		t.Fatal("no open tasks")
	}
	call(t, "DELETE", "/projects/1/members/1", asUser(t, "ana"), nil)
	logs := activityLogs(t)
	m := logs[0]
	idsJSON, _ := json.Marshal(ids)
	if m.Action != "member.removed" || m.ActorID != 2 || *m.TargetUserID != 1 || *m.Changes != `{"role":"member","unassignedTaskIds":`+string(idsJSON)+`}` {
		t.Errorf("member row = %+v %v", m, deref(m.Changes))
	}
	if len(logs)-1 != len(ids) {
		t.Fatalf("%d task rows, want %d", len(logs)-1, len(ids))
	}
	for i, r := range logs[1:] {
		if r.Action != "task.unassigned" || r.SubjectID != ids[i] || *r.TargetUserID != 1 || *r.Changes != `{"assigneeId":[1,null],"assigneeName":"Mira"}` {
			t.Errorf("task row = %+v %v", r, deref(r.Changes))
		}
	}
}

func TestActivityLeavingIsMemberLeftWithNoTarget(t *testing.T) {
	resetDB(t)
	call(t, "DELETE", "/projects/1/members/3", asUser(t, "budi"), nil)
	if r := activityLogs(t)[0]; r.Action != "member.left" || r.ActorID != 3 || r.TargetUserID != nil {
		t.Errorf("= %+v", r)
	}
	mustExec(t, "DELETE FROM activity_logs")
	if s, _ := call(t, "DELETE", "/projects/2/members/1", asUser(t, "mira"), nil); s != 422 {
		t.Errorf("the owner leaving = %d", s)
	}
	if n := len(activityLogs(t)); n != 0 {
		t.Errorf("%d rows written", n)
	}
}
