package main

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// --- variants.json (variants.test.ts) ---

func loadVariants(t *testing.T) *variants {
	t.Helper()
	body, err := seedFiles.ReadFile("seed/variants.json")
	if err != nil {
		t.Fatal(err)
	}
	v, err := parseVariants(body)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func values(v *variants, kind, field string) map[any]bool {
	out := map[any]bool{}
	for _, r := range v.kinds[kind] {
		out[r.get(field)] = true
	}
	return out
}

func sameSet(got map[any]bool, want ...any) bool {
	if len(got) != len(want) {
		return false
	}
	for _, w := range want {
		if !got[w] {
			return false
		}
	}
	return true
}

func TestVariantsEntries(t *testing.T) {
	v := loadVariants(t)
	idPattern := regexp.MustCompile(`^[a-z0-9-]+$`)
	seen := map[string]bool{}
	for kind, rows := range v.kinds {
		for _, r := range rows {
			id := r.str("id")
			if seen[id] {
				t.Errorf("%s %s: id used twice", kind, id)
			}
			seen[id] = true
			if !idPattern.MatchString(id) {
				t.Errorf("%s %q: id is not a slug", kind, id)
			}
			if r.str("why") == "" {
				t.Errorf("%s %s: no reason", kind, id)
			}
		}
	}
	if _, err := variantsSQL(v); err != nil {
		t.Errorf("a reference does not hold: %v", err)
	}
	for _, task := range v.kinds["tasks"] {
		if task.has("reviewer") {
			t.Errorf("%s names a reviewer; who reviews follows the roles (0040)", task.str("id"))
		}
	}
}

func TestVariantsRulesHold(t *testing.T) {
	v := loadVariants(t)
	divisionOf := map[string]string{}
	for _, p := range v.kinds["projects"] {
		divisionOf[p.str("id")] = p.str("division")
	}
	for _, task := range v.kinds["tasks"] {
		if p := task.str("project"); p != "" && task.str("division") != divisionOf[p] {
			t.Errorf("%s: outside its project's division", task.str("id"))
		}
	}
	for _, u := range v.kinds["users"] {
		n := 0
		for _, m := range v.kinds["divisionMembers"] {
			if m.str("user") == u.str("id") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s: in %d divisions, want 1 (0039)", u.str("id"), n)
		}
	}
	for _, p := range v.kinds["projects"] {
		n := 0
		for _, m := range v.kinds["projectMembers"] {
			if m.str("project") == p.str("id") && m.str("role") == "owner" {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s: %d owners, want 1 (0023)", p.str("id"), n)
		}
	}
}

func TestVariantsCoverEveryRoleAndStatus(t *testing.T) {
	v := loadVariants(t)
	for _, c := range []struct {
		kind, field string
		want        []any
	}{
		{"divisionMembers", "role", []any{"admin", "supervisor", "member", "viewer"}},
		{"projectMembers", "role", []any{"owner", "person-in-charge", "member", "viewer"}},
		{"projects", "status", []any{"planning", "in_progress", "completed", "cancelled"}},
		{"tasks", "status", []any{"waiting", "in_progress", "review", "done"}},
		{"personalTasks", "status", []any{"todo", "in_progress", "done"}},
	} {
		if got := values(v, c.kind, c.field); !sameSet(got, c.want...) {
			t.Errorf("%s.%s = %v, want %v", c.kind, c.field, got, c.want)
		}
	}
}

// A comment's file is its author's, on its task, sent with it (0042).
func TestVariantsACommentsFilesMatchIt(t *testing.T) {
	v := loadVariants(t)
	comments := map[string]*object{}
	for _, c := range v.kinds["comments"] {
		comments[c.str("id")] = c
	}
	files := map[string]int{}
	for _, a := range v.kinds["attachments"] {
		c := comments[a.str("comment")]
		if c == nil {
			continue
		}
		files[c.str("id")]++
		for _, field := range []string{"task", "user", "hoursAgo"} {
			if a.get(field) != c.get(field) {
				t.Errorf("%s: %s is %v, its comment's is %v", a.str("id"), field, a.get(field), c.get(field))
			}
		}
	}
	for id, c := range comments {
		if files[id] > commentMaxFiles || c.str("body") == "" && files[id] == 0 {
			t.Errorf("%s: %d files, text %q", id, files[id], c.str("body"))
		}
	}
}

func TestVariantsHaveTheEdgeCases(t *testing.T) {
	v := loadVariants(t)
	inAProject := values(v, "projectMembers", "user")
	some := func(kind string, f func(*object) bool) bool { return slices.ContainsFunc(v.kinds[kind], f) }
	checks := map[string]bool{
		"a user in no project":    some("users", func(u *object) bool { return !inAProject[u.get("id")] }),
		"must change password":    some("users", func(u *object) bool { return u.get("mustChangePassword") == true }),
		"a task with no assignee": some("tasks", func(t *object) bool { return t.get("assignee") == nil }),
		"an empty project": some("projects", func(p *object) bool {
			return !some("tasks", func(t *object) bool { return t.str("project") == p.str("id") })
		}),
		"an empty division": some("divisions", func(d *object) bool {
			return !some("projects", func(p *object) bool { return p.str("division") == d.str("id") }) &&
				!some("tasks", func(t *object) bool { return t.str("division") == d.str("id") })
		}),
		"a long title and note": some("tasks", func(t *object) bool { return len(t.str("name")) > 80 && len(t.str("description")) > 200 }),
	}
	for name, ok := range checks {
		if !ok {
			t.Errorf("no case: %s", name)
		}
	}
}

func TestVariantsGiveMiraEveryNotificationType(t *testing.T) {
	v := loadVariants(t)
	types := map[any]bool{}
	read, unread, today, earlier := false, false, false, false
	for _, n := range v.kinds["notifications"] {
		if n.str("user") != "mira" {
			continue
		}
		types[n.get("type")] = true
		if n.get("read") == true {
			read = true
		} else {
			unread = true
		}
		if num(n.get("hoursAgo")) < 24 {
			today = true
		} else {
			earlier = true
		}
		if (n.get("task") != nil) == (n.get("project") != nil) {
			t.Errorf("%s points at one thing", n.str("id"))
		}
	}
	if !sameSet(types, "task_assigned", "task_review_requested", "task_reviewed", "project_member_added") {
		t.Errorf("Mira's types = %v", types)
	}
	if !read || !unread || !today || !earlier {
		t.Error("Mira's notifications: read and unread, today and earlier")
	}
}

func TestVariantsScheduleStates(t *testing.T) {
	v := loadVariants(t)
	occ := func(id string) int {
		n := 0
		for _, task := range v.kinds["tasks"] {
			if task.str("recurring") == id {
				n++
			}
		}
		return n
	}
	has := func(f func(*object) bool) bool { return slices.ContainsFunc(v.kinds["recurring"], f) }
	active := func(s *object) bool { return s.str("status") == "Active" && occ(s.str("id")) > 0 }
	checks := map[string]bool{
		"never ends, 5 tasks": has(func(s *object) bool {
			return active(s) && occ(s.str("id")) >= 5 && s.get("endsOnInDays") == nil && s.get("endsAfter") == nil
		}),
		"every 2 weeks": has(func(s *object) bool { return active(s) && num(s.get("every")) > 1 && s.str("frequency") == "weekly" }),
		"after N":       has(func(s *object) bool { return active(s) && s.get("endsAfter") != nil }),
		"until a date":  has(func(s *object) bool { return active(s) && num(s.get("endsOnInDays")) > 0 }),
		"not started": has(func(s *object) bool {
			return s.str("status") == "Active" && occ(s.str("id")) == 0 && num(s.get("nextRunInDays")) > 0
		}),
		"ended":  has(func(s *object) bool { return s.str("status") == "Ended" }),
		"paused": has(func(s *object) bool { return s.str("status") == "Paused" && s.get("pausedDaysAgo") != nil }),
	}
	for name, ok := range checks {
		if !ok {
			t.Errorf("no schedule: %s", name)
		}
	}
	if len(values(v, "recurring", "division")) < 2 {
		t.Error("schedules in more than one division")
	}
}

// --- variants.sql (variants-sql.test.ts, what needs no route) ---

func seedVariants(t *testing.T) (*variants, *variantsOut, func(kind, slug string) int) {
	t.Helper()
	v := loadVariants(t)
	out, err := variantsSQL(v)
	if err != nil {
		t.Fatal(err)
	}
	execAll(t, strings.Join(out.statements, "\n"))
	idOf := func(kind, slug string) int {
		for i, r := range v.kinds[kind] {
			if r.str("id") == slug {
				return i + 1
			}
		}
		t.Fatalf("%s %s: not in variants.json", kind, slug)
		return 0
	}
	return v, out, idOf
}

func TestVariantsSQLWritesOneRowPerEntryWithTheFixturesIDs(t *testing.T) {
	_, out, _ := seedVariants(t)
	for kind, table := range map[string]string{
		"users": "users", "divisions": "divisions", "divisionMembers": "division_members", "projects": "projects",
		"projectMembers": "project_members", "tasks": "tasks", "personalTasks": "personal_tasks", "recurring": "recurring_tasks",
	} {
		got := column[int](t, "SELECT id FROM "+table+" ORDER BY id")
		var want []int
		for _, r := range out.fixture.get(kind).([]any) {
			want = append(want, r.(*object).get("id").(int))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s ids = %v, want the fixture's %v", kind, got, want)
		}
	}
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE reviewer_id IS NOT NULL"); n != 0 {
		t.Error("a task names a reviewer; who reviews follows the roles (0040)")
	}
}

func TestVariantsSQLKeepsItsPeople(t *testing.T) {
	_, _, idOf := seedVariants(t)
	lead := one[string](t, `SELECT u.name FROM division_members m JOIN users u ON u.id = m.user_id
		WHERE m.division_id = ? AND m.role_type IN ('admin', 'supervisor') ORDER BY m.created_at, m.id LIMIT 1`, idOf("divisions", "tech"))
	if lead != "Ana" {
		t.Errorf("tech's first lead = %s, want Ana", lead)
	}
	if s := one[string](t, "SELECT status FROM projects WHERE id = ?", idOf("projects", "legacy-cms")); s != "cancelled" {
		t.Errorf("legacy-cms = %s", s)
	}
	if m := one[int](t, "SELECT must_change_password FROM users WHERE id = ?", idOf("users", "hana")); m != 1 {
		t.Error("Hana must change her password")
	}
	if k := one[string](t, "SELECT kind FROM proofs WHERE task_id = ?", idOf("tasks", "web-review")); k != "link" {
		t.Errorf("web-review's proof = %s, want link", k)
	}
}

func TestVariantsSQLPutsDueDatesOnTheTeamsDay(t *testing.T) {
	v, _, idOf := seedVariants(t)
	for _, task := range v.kinds["tasks"] {
		if task.get("dueInDays") == nil {
			continue
		}
		got := one[string](t, "SELECT DATE(due_date + INTERVAL 7 HOUR) FROM tasks WHERE id = ?", idOf("tasks", task.str("id")))
		if want := teamDay(int(num(task.get("dueInDays")))); got != want {
			t.Errorf("%s due %s, want %s", task.str("id"), got, want)
		}
	}
}

func TestVariantsSQLNotificationsLandWithTheirTargets(t *testing.T) {
	_, _, idOf := seedVariants(t)
	var data struct {
		ActorID   int    `json:"actorId"`
		TaskID    int    `json:"taskId"`
		TaskName  string `json:"taskName"`
		ProjectID int    `json:"projectId"`
	}
	var raw string
	var readAt *string
	if err := testDB.QueryRow("SELECT data, read_at FROM notifications WHERE id = 'n-review-requested'").Scan(&raw, &readAt); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatal(err)
	}
	if data.ActorID != idOf("users", "budi") || data.TaskID != idOf("tasks", "web-to-review") || data.TaskName != "Check the onboarding screenshots" || readAt != nil {
		t.Errorf("n-review-requested = %s, read %v", raw, readAt)
	}
	raw = one[string](t, "SELECT data FROM notifications WHERE id = 'n-added'")
	data.ProjectID = 0
	json.Unmarshal([]byte(raw), &data)
	if data.ProjectID != idOf("projects", "tasko-app") {
		t.Errorf("n-added = %s", raw)
	}
}

func TestVariantsSQLRecurringSchedules(t *testing.T) {
	_, out, idOf := seedVariants(t)
	rows, err := testDB.Query(`SELECT r.id, r.status, r.run_count, r.next_run_at, r.next_run_at > UTC_TIMESTAMP(),
		(SELECT COUNT(*) FROM tasks t WHERE t.recurring_task_id = r.id),
		(SELECT MAX(t.due_date) FROM tasks t WHERE t.recurring_task_id = r.id),
		(SELECT COUNT(*) FROM tasks t WHERE t.recurring_task_id = r.id AND DATE_FORMAT(t.due_date + INTERVAL 7 HOUR, '%H:%i') <> r.due_time)
		FROM recurring_tasks r ORDER BY r.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
		var id, runCount, linked, offTime int
		var status string
		var next, latest *string
		var later *int
		if err := rows.Scan(&id, &status, &runCount, &next, &later, &linked, &latest, &offTime); err != nil {
			t.Fatal(err)
		}
		if runCount != linked {
			t.Errorf("%d: run_count %d, %d linked", id, runCount, linked)
		}
		if offTime != 0 {
			t.Errorf("%d: %d tasks not due at its time", id, offTime)
		}
		switch {
		case status != "Active":
			if next != nil {
				t.Errorf("%d: %s with a next run", id, status)
			}
		case linked > 0:
			if next == nil || latest == nil || *next != *latest {
				t.Errorf("%d: next run %v, want the latest occurrence %v", id, next, latest)
			}
		default:
			if later == nil || *later != 1 {
				t.Errorf("%d: not started, should start later", id)
			}
		}
	}
	if want := len(out.fixture.get("recurring").([]any)); n != want {
		t.Errorf("%d schedules, want %d", n, want)
	}
	days := one[string](t, "SELECT schedule_days FROM recurring_tasks WHERE id = ?", idOf("recurring", "rec-sprint-report"))
	if days != `{"every":2,"weekdays":[5]}` {
		t.Errorf("schedule_days = %s", days)
	}
}

func TestVariantsFixturePointsAtTheSQLsIDs(t *testing.T) {
	v := loadVariants(t)
	out, err := variantsSQL(v)
	if err != nil {
		t.Fatal(err)
	}
	find := func(kind, slug string) *object {
		for _, r := range out.fixture.get(kind).([]any) {
			if o := r.(*object); o.get("slug") == slug {
				return o
			}
		}
		t.Fatalf("%s %s not in the fixture", kind, slug)
		return nil
	}
	id := func(kind, slug string) any { return find(kind, slug).get("id") }
	task := find("tasks", "web-review")
	if task.get("assignee") != id("users", "budi") || task.get("creator") != id("users", "ana") || task.get("project") != id("projects", "tasko-web") {
		t.Errorf("web-review = %s", jsJSON(task, ""))
	}
	if !regexp.MustCompile(`^TECH-\d{4}$`).MatchString(task.str("code")) {
		t.Errorf("code = %s", task.str("code"))
	}
	n := find("notifications", "n-review-requested")
	if n.get("id") != "n-review-requested" || n.get("task") != id("tasks", "web-to-review") {
		t.Errorf("n-review-requested = %s", jsJSON(n, ""))
	}
}

func TestJSJSONWritesAsJSONStringify(t *testing.T) {
	v, err := parseJSON([]byte(`{"b":1,"a":[],"c":{},"d":["x<y\n",true,null,{"z":-1.5}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"b\": 1,\n  \"a\": [],\n  \"c\": {},\n  \"d\": [\n    \"x<y\\n\",\n    true,\n    null,\n    {\n      \"z\": -1.5\n    }\n  ]\n}"
	if got := jsJSON(v, ""); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
