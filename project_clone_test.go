package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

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
