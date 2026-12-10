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
