package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Ported from tasko-cloudflare: projects.test.ts, project-info.test.ts,
// project-clone-cancel.test.ts, project-variants.test.ts (its database
// cases), members.test.ts, and activity.test.ts's projects and members.

func decode[T any](t *testing.T, raw string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("%v in %s", err, raw)
	}
	return v
}

func asUser(t *testing.T, who string) string { return login(t, who+"@arcbyte.dev") }

func idOfName(t *testing.T, table, name string) int64 {
	t.Helper()
	return one[int64](t, "SELECT id FROM "+table+" WHERE name = ?", name)
}

// --- projects.test.ts ---

func createProject(t *testing.T, token string, b any) (int, string) {
	t.Helper()
	return call(t, "POST", "/projects", token, b)
}

func TestProjectsAnAdminCreatesOneOwnsItAndSeesItAsATab(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	status, raw := createProject(t, ana, map[string]any{"divisionId": 1, "name": "  Launch  ", "description": "go", "dueDate": "2026-12-31T00:00:00+07:00"})
	if status != 201 {
		t.Fatalf("= %d %s", status, raw)
	}
	id := int64(decode[map[string]any](t, raw)["id"].(float64))
	if want := fmt.Sprintf(`{"kind":"project","id":%d,"name":"Launch","role":"owner","divisionId":1}`, id); raw != want {
		t.Errorf("= %s, want %s", raw, want)
	}
	row := one[string](t, "SELECT CONCAT_WS('|', status, creator_id, division_id, due_date, description) FROM projects WHERE id = ?", id)
	if row != "planning|2|1|2026-12-31|go" {
		t.Errorf("row = %s", row)
	}
	members := column[string](t, "SELECT CONCAT_WS('|', user_id, role, IFNULL(invited_by, 'null')) FROM project_members WHERE project_id = ?", id)
	if !slices.Equal(members, []string{"2|owner|null"}) {
		t.Errorf("members = %v", members)
	}
	found := false
	for _, x := range getJSON[[]tab](t, ana, "/tabs") {
		found = found || (x.Kind == "project" && x.ID == id)
	}
	if !found {
		t.Error("not in /tabs")
	}
}

func TestProjectsASupervisorCanCreateOneToo(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE division_members SET role_type = 'supervisor' WHERE user_id = 2 AND division_id = 1")
	if s, _ := createProject(t, asUser(t, "ana"), map[string]any{"divisionId": 1, "name": "x"}); s != 201 {
		t.Errorf("= %d", s)
	}
}

func TestProjectsAPlainMemberAnOutsiderOrADeletedDivisionGets403(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	if s, _ := createProject(t, asUser(t, "mira"), map[string]any{"divisionId": 1, "name": "x"}); s != 403 {
		t.Errorf("a member = %d", s)
	}
	if s, _ := createProject(t, ana, map[string]any{"divisionId": 999, "name": "x"}); s != 403 {
		t.Errorf("another division = %d", s)
	}
	mustExec(t, "UPDATE divisions SET deleted_at = UTC_TIMESTAMP() WHERE id = 1")
	if s, _ := createProject(t, ana, map[string]any{"divisionId": 1, "name": "x"}); s != 403 {
		t.Errorf("a deleted division = %d", s)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM projects WHERE name = 'x'"); n != 0 {
		t.Errorf("%d made", n)
	}
}

func TestProjectsRefuseABadBody(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	for _, b := range []any{
		map[string]any{"divisionId": 1, "name": "  "}, map[string]any{"divisionId": 1}, map[string]any{"name": "x"},
		map[string]any{"divisionId": "1", "name": "x"}, map[string]any{"divisionId": 1, "name": "x", "dueDate": "soon"},
		map[string]any{"divisionId": 1, "name": "x", "dueDate": "2026-02-30"}, json.RawMessage("[1]"), json.RawMessage("null"),
	} {
		if s, _ := createProject(t, ana, b); s != 400 {
			t.Errorf("%v = %d", b, s)
		}
	}
	// 1.0 is an integer, as Number.isInteger counts it.
	if s, _ := createProject(t, ana, json.RawMessage(`{"divisionId":1.0,"name":"x"}`)); s != 201 {
		t.Errorf("divisionId 1.0 = %d", s)
	}
}

func TestProjectsCreateWithMembersLogsAndTellsEachOne(t *testing.T) {
	resetDB(t)
	_, raw := createProject(t, asUser(t, "ana"), map[string]any{"divisionId": 1, "name": "Launch",
		"members": []any{map[string]any{"userId": 1, "role": "person-in-charge"}, map[string]any{"userId": 3}, map[string]any{"userId": 4, "role": "viewer"}}})
	id := int64(decode[map[string]any](t, raw)["id"].(float64))
	members := column[string](t, "SELECT CONCAT_WS('|', user_id, role, IFNULL(invited_by, 'null')) FROM project_members WHERE project_id = ? ORDER BY user_id", id)
	if !slices.Equal(members, []string{"1|person-in-charge|2", "2|owner|null", "3|member|2", "4|viewer|2"}) {
		t.Errorf("members = %v", members)
	}
	told := column[int64](t, "SELECT notifiable_id FROM notifications WHERE type = 'project_member_added' ORDER BY notifiable_id")
	if !slices.Equal(told, []int64{1, 3, 4}) {
		t.Errorf("told = %v", told)
	}
	data := decode[map[string]any](t, one[string](t, "SELECT data FROM notifications WHERE notifiable_id = 1"))
	if fmt.Sprint(data) != fmt.Sprint(map[string]any{"projectId": float64(id), "projectName": "Launch", "actorId": 2.0}) {
		t.Errorf("data = %v", data)
	}
	logs := column[string](t, "SELECT CONCAT_WS('|', action, project_id, IFNULL(target_user_id, 'null')) FROM activity_logs WHERE project_id = ? ORDER BY id", id)
	want := []string{fmt.Sprintf("project.created|%d|null", id), fmt.Sprintf("member.added|%d|1", id), fmt.Sprintf("member.added|%d|3", id), fmt.Sprintf("member.added|%d|4", id)}
	if !slices.Equal(logs, want) {
		t.Errorf("logs = %v", logs)
	}
}

func TestProjectsRefuseAnOwnerTheCreatorARepeatAnUnknownOrAnInactiveMember(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	launch := func(members any) int {
		s, _ := createProject(t, ana, map[string]any{"divisionId": 1, "name": "Launch", "members": members})
		return s
	}
	m := func(fields ...any) map[string]any {
		out := map[string]any{}
		for i := 0; i < len(fields); i += 2 {
			out[fields[i].(string)] = fields[i+1]
		}
		return out
	}
	for _, c := range []struct {
		members any
		want    int
	}{
		{[]any{m("userId", 1, "role", "owner")}, 422},
		{[]any{m("userId", 2)}, 400},
		{[]any{m("userId", 1), m("userId", 1)}, 400},
		{[]any{m("userId", 999)}, 404},
		{"all", 400},
		{[]any{m("userId", 1, "role", nil)}, 400},
		{[]any{5}, 400},
	} {
		if s := launch(c.members); s != c.want {
			t.Errorf("%v = %d, want %d", c.members, s, c.want)
		}
	}
	mustExec(t, "UPDATE users SET is_active = 0 WHERE id = 3")
	if s := launch([]any{m("userId", 3)}); s != 422 {
		t.Errorf("inactive = %d", s)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM projects WHERE name = 'Launch'"); n != 0 {
		t.Errorf("%d made", n)
	}
}

// --- project-info.test.ts (on the variants: brand-refresh, Ana owner,
// Citra PIC, Budi member, Dimas viewer) ---

func editProject(t *testing.T, who string, id int64, b any) (int, string) {
	t.Helper()
	return call(t, "PATCH", fmt.Sprintf("/projects/%d", id), asUser(t, who), b)
}

func TestProjectInfoForAnyMember(t *testing.T) {
	seedVariants(t)
	brand := idOfName(t, "projects", "brand-refresh")
	status, raw := call(t, "GET", fmt.Sprintf("/projects/%d", brand), asUser(t, "dimas"), nil)
	if status != 200 {
		t.Fatalf("= %d %s", status, raw)
	}
	info := decode[projectInfo](t, raw)
	if info.ID != brand || info.Name != "brand-refresh" || info.Status != "in_progress" ||
		*info.Description != "New logo, colours and landing page for the 2027 launch." ||
		!regexp.MustCompile(`^\d{4}-\d\d-\d\d$`).MatchString(*info.DueDate) ||
		info.Division != (idName{1, "tech"}) || info.Owner.Name != "Ana" || info.PersonInCharge.Name != "Citra" || info.MemberCount != 4 {
		t.Errorf("= %s", raw)
	}
	// Six top-level live tasks; the sub-tasks and the archived pair don't count.
	if c := info.Counts; c.Waiting != 3 || c.InProgress != 1 || c.Review != 1 || c.Done != 1 {
		t.Errorf("counts = %+v", c)
	}
	if !strings.Contains(raw, `"counts":{"waiting":3,"in_progress":1,"review":1,"done":1}`) {
		t.Errorf("counts JSON in %s", raw)
	}
}

func TestProjectInfoZerosAndNullsForAnEmptyProjectAnd403ToANonMember(t *testing.T) {
	seedVariants(t)
	infra := idOfName(t, "projects", "infra")
	_, raw := call(t, "GET", fmt.Sprintf("/projects/%d", infra), asUser(t, "eka"), nil)
	for _, want := range []string{`"dueDate":null`, `"personInCharge":null`, `"counts":{"waiting":0,"in_progress":0,"review":0,"done":0}`} {
		if !strings.Contains(raw, want) {
			t.Errorf("no %s in %s", want, raw)
		}
	}
	if s, _ := call(t, "GET", fmt.Sprintf("/projects/%d", idOfName(t, "projects", "brand-refresh")), asUser(t, "mira"), nil); s != 403 {
		t.Errorf("Mira = %d", s)
	}
}

func TestProjectEditByTheOwnerAndAPICIsLogged(t *testing.T) {
	seedVariants(t)
	brand := idOfName(t, "projects", "brand-refresh")
	status, raw := editProject(t, "ana", brand, map[string]any{"name": "  Brand 2027 ", "description": "New look.", "dueDate": "2027-01-15T09:00:00+07:00"})
	if want := fmt.Sprintf(`{"id":%d,"name":"Brand 2027","description":"New look.","dueDate":"2027-01-15"}`, brand); status != 200 || raw != want {
		t.Errorf("= %d %s", status, raw)
	}
	if s, _ := editProject(t, "citra", brand, map[string]any{"description": nil}); s != 200 {
		t.Errorf("Citra = %d", s)
	}
	if row := one[string](t, "SELECT CONCAT_WS('|', name, IFNULL(description, 'null'), due_date) FROM projects WHERE id = ?", brand); row != "Brand 2027|null|2027-01-15" {
		t.Errorf("row = %s", row)
	}
	changes := decode[map[string][]any](t, one[string](t, "SELECT changes FROM activity_logs WHERE action = 'project.updated' ORDER BY id LIMIT 1"))
	if fmt.Sprint(changes["name"]) != "[brand-refresh Brand 2027]" || changes["dueDate"][1] != "2027-01-15" {
		t.Errorf("changes = %v", changes)
	}
	if _, ok := changes["dueDate"][0].(string); !ok {
		t.Errorf("old due date = %v", changes["dueDate"][0])
	}
	// The keys in the order they're checked.
	if raw := one[string](t, "SELECT changes FROM activity_logs WHERE action = 'project.updated' ORDER BY id LIMIT 1"); !strings.HasPrefix(raw, `{"name":["brand-refresh","Brand 2027"],"description":[`) {
		t.Errorf("changes = %s", raw)
	}
}

func TestProjectEditLogsNothingWhenNothingChanges(t *testing.T) {
	seedVariants(t)
	if s, _ := editProject(t, "ana", idOfName(t, "projects", "brand-refresh"), map[string]any{"name": "brand-refresh"}); s != 200 {
		t.Errorf("= %d", s)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM activity_logs WHERE action = 'project.updated'"); n != 0 {
		t.Errorf("%d logged", n)
	}
}

func TestProjectEditRefusals(t *testing.T) {
	seedVariants(t)
	brand := idOfName(t, "projects", "brand-refresh")
	for _, who := range []string{"budi", "dimas", "mira"} {
		if s, _ := editProject(t, who, brand, map[string]any{"name": "x"}); s != 403 {
			t.Errorf("%s = %d", who, s)
		}
	}
	for _, b := range []map[string]any{{"name": "  "}, {"name": 3}, {"description": 4}, {"dueDate": "soon"}} {
		if s, _ := editProject(t, "ana", brand, b); s != 400 {
			t.Errorf("%v = %d", b, s)
		}
	}
	if s, _ := editProject(t, "ana", idOfName(t, "projects", "legacy-cms"), map[string]any{"name": "x"}); s != 409 {
		t.Errorf("cancelled = %d", s)
	}
}

// --- project-clone-cancel.test.ts ---

type copied struct {
	id      int64
	tasks   []map[string]any
	members map[string]string
}

func copyOf(t *testing.T, status int, raw string) copied {
	t.Helper()
	if status != 201 {
		t.Fatalf("clone = %d %s", status, raw)
	}
	id := int64(decode[map[string]any](t, raw)["id"].(float64))
	rows, err := testDB.Query(`SELECT t.name, t.status, t.due_date, t.assignee_id, t.reviewer_id, t.required_proof_type, p.name
		FROM tasks t LEFT JOIN tasks p ON p.id = t.parent_id WHERE t.project_id = ? ORDER BY t.id`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := copied{id: id, members: map[string]string{}}
	for rows.Next() {
		var name, status string
		var due, proof, parent *string
		var assignee, reviewer *int64
		rows.Scan(&name, &status, &due, &assignee, &reviewer, &proof, &parent)
		out.tasks = append(out.tasks, map[string]any{"name": name, "status": status, "due": due, "assignee": assignee, "reviewer": reviewer, "proof": proof, "parent": parent})
	}
	for _, m := range column[string](t, "SELECT CONCAT(u.name, '=', m.role) FROM project_members m JOIN users u ON u.id = m.user_id WHERE m.project_id = ?", id) {
		name, role, _ := strings.Cut(m, "=")
		out.members[name] = role
	}
	return out
}

func clone(t *testing.T, who string, brand int64, copy string, extra map[string]any) (int, string) {
	t.Helper()
	b := map[string]any{"name": "brand-refresh (copy)", "copy": copy}
	for k, v := range extra {
		b[k] = v
	}
	return call(t, "POST", fmt.Sprintf("/projects/%d/clone", brand), asUser(t, who), b)
}

func taskNamed(t *testing.T, c copied, name string) map[string]any {
	for _, x := range c.tasks {
		if x["name"] == name {
			return x
		}
	}
	t.Fatalf("no task %s", name)
	return nil
}

func TestCloneTasksOnly(t *testing.T) {
	seedVariants(t)
	brand := idOfName(t, "projects", "brand-refresh")
	s, raw := clone(t, "citra", brand, "tasks", map[string]any{"description": "Again.", "dueDate": "2027-02-01"})
	c := copyOf(t, s, raw)
	if fmt.Sprint(c.members) != "map[Citra:owner]" {
		t.Errorf("members = %v", c.members)
	}
	got := names(c.tasks, func(m map[string]any) string { return m["name"].(string) })
	want := []string{"Draft the logo brief", "Pick a type face", "Collect brand references", "Approve the colour palette", "Audit the old brand",
		"Build the landing page", "Write the hero copy", "Set up the page template"}
	if !slices.Equal(got, want) {
		t.Errorf("tasks = %v", got)
	}
	var parents []string
	for _, x := range c.tasks {
		if x["status"] != "waiting" || x["due"].(*string) != nil || x["assignee"].(*int64) != nil || x["reviewer"].(*int64) != nil {
			t.Errorf("%s is not fresh: %v", x["name"], x)
		}
		if p := x["parent"].(*string); p != nil {
			parents = append(parents, *p)
		}
	}
	if !slices.Equal(parents, []string{"Build the landing page", "Build the landing page"}) {
		t.Errorf("parents = %v", parents)
	}
	if p := taskNamed(t, c, "Approve the colour palette")["proof"].(*string); p == nil || *p != "image" {
		t.Errorf("proof rule = %v", p)
	}
	row := one[string](t, "SELECT CONCAT_WS('|', status, description, due_date, creator_id) FROM projects WHERE name = 'brand-refresh (copy)'")
	if want := fmt.Sprintf("planning|Again.|2027-02-01|%d", idOfName(t, "users", "Citra")); row != want {
		t.Errorf("project = %s, want %s", row, want)
	}
	// Each copy got the next code in the division.
	codes := column[string](t, "SELECT code FROM tasks WHERE project_id = ? ORDER BY id", c.id)
	for _, code := range codes {
		if !regexp.MustCompile(`^TECH-\d{4}$`).MatchString(code) {
			t.Errorf("code %s", code)
		}
	}
	if n := one[int](t, "SELECT COUNT(DISTINCT code) FROM tasks"); n != one[int](t, "SELECT COUNT(*) FROM tasks") {
		t.Error("a code is used twice")
	}
}

func TestCloneTasksAndTeam(t *testing.T) {
	seedVariants(t)
	s, raw := clone(t, "citra", idOfName(t, "projects", "brand-refresh"), "team", nil)
	c := copyOf(t, s, raw)
	if fmt.Sprint(c.members) != "map[Ana:member Budi:member Citra:owner Dimas:viewer]" {
		t.Errorf("members = %v", c.members)
	}
	for _, x := range c.tasks {
		if x["assignee"].(*int64) != nil {
			t.Errorf("%s keeps its assignee", x["name"])
		}
	}
	if n := one[int](t, "SELECT COUNT(*) FROM notifications WHERE type = 'project_member_added' AND data LIKE ?", fmt.Sprintf(`%%"projectId":%d,%%`, c.id)); n != 3 {
		t.Errorf("told %d, want 3", n)
	}
}

func TestCloneTasksTeamAndAssignees(t *testing.T) {
	seedVariants(t)
	s, raw := clone(t, "citra", idOfName(t, "projects", "brand-refresh"), "assignees", nil)
	c := copyOf(t, s, raw)
	review := taskNamed(t, c, "Approve the colour palette")
	if a := review["assignee"].(*int64); a == nil || *a != idOfName(t, "users", "Budi") || review["reviewer"].(*int64) != nil || review["status"] != "waiting" {
		t.Errorf("review = %v", review)
	}
	if taskNamed(t, c, "Pick a type face")["assignee"].(*int64) != nil {
		t.Error("Pick a type face has an assignee")
	}
}

func TestCloneRefusals(t *testing.T) {
	seedVariants(t)
	brand := idOfName(t, "projects", "brand-refresh")
	if s, _ := clone(t, "budi", brand, "tasks", nil); s != 403 {
		t.Errorf("budi = %d", s)
	}
	if s, _ := clone(t, "mira", brand, "tasks", nil); s != 403 {
		t.Errorf("mira = %d", s)
	}
	if s, _ := clone(t, "citra", brand, "everything", nil); s != 400 {
		t.Errorf("a bad copy = %d", s)
	}
	if s, _ := call(t, "POST", fmt.Sprintf("/projects/%d/clone", brand), asUser(t, "citra"), map[string]any{"name": "  ", "copy": "tasks"}); s != 400 {
		t.Errorf("a blank name = %d", s)
	}
}

func TestCancelOnlyTheOwnerOnceAndItLeavesTabs(t *testing.T) {
	seedVariants(t)
	brand := idOfName(t, "projects", "brand-refresh")
	path := fmt.Sprintf("/projects/%d/cancel", brand)
	if s, _ := call(t, "POST", path, asUser(t, "citra"), map[string]any{}); s != 403 {
		t.Errorf("Citra = %d", s)
	}
	ana := asUser(t, "ana")
	if s, raw := call(t, "POST", path, ana, map[string]any{}); s != 200 || raw != fmt.Sprintf(`{"id":%d,"status":"cancelled"}`, brand) {
		t.Errorf("= %d %s", s, raw)
	}
	if s, _ := call(t, "POST", path, ana, map[string]any{}); s != 409 {
		t.Errorf("again = %d", s)
	}
	if slices.Contains(names(getJSON[[]tab](t, ana, "/tabs"), tabName), "brand-refresh") {
		t.Error("still in /tabs")
	}
	// Open tasks keep their status.
	if st := one[string](t, "SELECT status FROM tasks WHERE name = 'Collect brand references' AND project_id = ?", brand); st != "in_progress" {
		t.Errorf("status = %s", st)
	}
}

// The project routes of "refuses every write to the cancelled project and
// its tasks"; the task routes' half comes with them in v2-A31.
func TestCancelledProjectRefusesEveryProjectWriteAndReadsStillAnswer(t *testing.T) {
	seedVariants(t)
	brand := idOfName(t, "projects", "brand-refresh")
	call(t, "POST", fmt.Sprintf("/projects/%d/cancel", brand), asUser(t, "ana"), map[string]any{})
	budi, gita := idOfName(t, "users", "Budi"), idOfName(t, "users", "Gita")
	for _, w := range []struct {
		who, method, path string
		body              any
	}{
		{"ana", "PATCH", fmt.Sprintf("/projects/%d", brand), map[string]any{"name": "x"}},
		{"ana", "POST", fmt.Sprintf("/projects/%d/members", brand), map[string]any{"userId": gita}},
		{"ana", "PATCH", fmt.Sprintf("/projects/%d/members/%d", brand, budi), map[string]any{"role": "viewer"}},
		{"ana", "DELETE", fmt.Sprintf("/projects/%d/members/%d", brand, budi), map[string]any{}},
		{"budi", "DELETE", fmt.Sprintf("/projects/%d/members/%d", brand, budi), map[string]any{}},
	} {
		if s, _ := call(t, w.method, w.path, asUser(t, w.who), w.body); s != 409 {
			t.Errorf("%s %s = %d, want 409", w.method, w.path, s)
		}
	}
	if s, _ := call(t, "GET", fmt.Sprintf("/projects/%d", brand), asUser(t, "dimas"), nil); s != 200 {
		t.Errorf("Info = %d", s)
	}
	if s, _ := call(t, "GET", fmt.Sprintf("/tabs/project/%d/tasks", brand), asUser(t, "budi"), nil); s != 200 {
		t.Errorf("its tasks = %d", s)
	}
}

func TestReopenOnlyTheOwnerAndOnlyACancelledProject(t *testing.T) {
	seedVariants(t)
	brand := idOfName(t, "projects", "brand-refresh")
	ana := asUser(t, "ana")
	reopen := fmt.Sprintf("/projects/%d/reopen", brand)
	if s, _ := call(t, "POST", reopen, ana, map[string]any{}); s != 409 {
		t.Errorf("open = %d", s)
	}
	call(t, "POST", fmt.Sprintf("/projects/%d/cancel", brand), ana, map[string]any{})
	if s, _ := call(t, "POST", reopen, asUser(t, "citra"), map[string]any{}); s != 403 {
		t.Errorf("Citra = %d", s)
	}
	if _, raw := call(t, "POST", reopen, ana, map[string]any{}); raw != fmt.Sprintf(`{"id":%d,"status":"in_progress"}`, brand) {
		t.Errorf("= %s", raw)
	}
	if s, _ := call(t, "PATCH", fmt.Sprintf("/projects/%d", brand), ana, map[string]any{"name": "Brand"}); s != 200 {
		t.Errorf("edit = %d", s)
	}
	got := column[string](t, "SELECT action FROM activity_logs WHERE action LIKE 'project.%' ORDER BY id")
	if !slices.Equal(got, []string{"project.cancelled", "project.reopened", "project.updated"}) {
		t.Errorf("= %v", got)
	}
}

// --- project-variants.test.ts (in the database) ---

func TestProjectVariantsInTheDatabase(t *testing.T) {
	seedVariants(t)
	if p := one[string](t, "SELECT p.name FROM tasks t JOIN tasks p ON p.id = t.parent_id WHERE t.name = 'Write the hero copy'"); p != "Build the landing page" {
		t.Errorf("parent = %s", p)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE name = 'Old mascot sketches' AND cancelled_date IS NOT NULL"); n != 1 {
		t.Error("Old mascot sketches is not archived")
	}
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE name = 'Build the landing page' AND cancelled_date IS NULL"); n != 1 {
		t.Error("Build the landing page is archived")
	}
	budi := asUser(t, "budi")
	var brand int64
	for _, x := range getJSON[[]tab](t, budi, "/tabs") {
		if x.Name == "brand-refresh" {
			brand = x.ID
		}
	}
	got := names(getJSON[[]task](t, budi, fmt.Sprintf("/tabs/project/%d/tasks", brand)), func(x task) string { return x.Name })
	if len(got) != 6 || slices.Contains(got, "Write the hero copy") || slices.Contains(got, "Old mascot sketches") {
		t.Errorf("= %v", got)
	}
}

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

func TestNextTaskCode(t *testing.T) {
	resetDB(t)
	code := func() string {
		return one[string](t, "SELECT "+nextTaskCode("d.prefix")+" FROM divisions d WHERE d.id = 1")
	}
	if got := code(); got != "TECH-0002" {
		t.Errorf("after TECH-0001 = %s", got)
	}
	// D1's printf pads and never cuts.
	mustExec(t, "UPDATE tasks SET code = 'TECH-12345' WHERE code = 'TECH-0001'")
	if got := code(); got != "TECH-12346" {
		t.Errorf("after TECH-12345 = %s", got)
	}
	// A tail that isn't a number counts as 0, and another prefix's codes don't count.
	mustExec(t, "UPDATE tasks SET code = 'TECH-abc' WHERE code = 'TECH-12345'")
	mustExec(t, "INSERT INTO divisions (id, prefix, name, slug) VALUES (2, 'TECHX', 'x', 'x')")
	mustExec(t, "INSERT INTO tasks (code, division_id, creator_id, name) VALUES ('TECHX-0099', 2, 1, 'x')")
	if got := code(); got != "TECH-0001" {
		t.Errorf("= %s, want TECH-0001", got)
	}
}
