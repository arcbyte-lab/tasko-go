package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"testing"
)

// Ported from tasko-cloudflare: tabs.test.ts, empty-home.test.ts, the /tabs
// case of tabs-cancelled.test.ts, notifications.test.ts (the bell),
// notification-targets.test.ts, activity.test.ts (logRow), and the /tabs and
// bell cases of cases.test.ts and variants-sql.test.ts.

func getJSON[T any](t *testing.T, token, path string) T {
	t.Helper()
	status, body := call(t, "GET", path, token, nil)
	if status != 200 {
		t.Fatalf("%s = %d %s", path, status, body)
	}
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%s: %v in %s", path, err, body)
	}
	return v
}

func names[T any](list []T, name func(T) string) []string {
	out := make([]string, len(list))
	for i, x := range list {
		out[i] = name(x)
	}
	return out
}

func tabName(t tab) string { return t.Name }

// --- tabs.test.ts ---

func TestTabsListPrivateThenDivisionsThenProjectsWithTheViewersRole(t *testing.T) {
	resetDB(t)
	_, body := call(t, "GET", "/tabs", login(t, "mira@arcbyte.dev"), nil)
	want := `[{"kind":"private","id":0,"name":"private","role":null,"divisionId":null},` +
		`{"kind":"division","id":1,"name":"tech","role":"member","divisionId":null},` +
		`{"kind":"project","id":1,"name":"tasko-app","role":"member","divisionId":1},` +
		`{"kind":"project","id":2,"name":"tasko-web","role":"owner","divisionId":1}]`
	if body != want {
		t.Errorf("/tabs = %s\nwant    %s", body, want)
	}
	ana := getJSON[[]tab](t, login(t, "ana@arcbyte.dev"), "/tabs")
	got := []any{}
	for _, x := range ana {
		if x.Role == nil {
			got = append(got, nil)
		} else {
			got = append(got, *x.Role)
		}
	}
	if fmt.Sprint(got) != fmt.Sprint([]any{nil, "admin", "person-in-charge", "person-in-charge"}) {
		t.Errorf("Ana's roles = %v", got)
	}
}

func TestTabsLeaveOutArchivedProjectsAndOnesTheViewerLeft(t *testing.T) {
	resetDB(t)
	mira := login(t, "mira@arcbyte.dev")
	mustExec(t, "UPDATE projects SET status = 'archived' WHERE id = 1")
	if got := names(getJSON[[]tab](t, mira, "/tabs"), tabName); !slices.Equal(got, []string{"private", "tech", "tasko-web"}) {
		t.Errorf("= %v", got)
	}
	mustExec(t, "DELETE FROM project_members WHERE project_id = 2 AND user_id = 1")
	if got := names(getJSON[[]tab](t, mira, "/tabs"), tabName); !slices.Equal(got, []string{"private", "tech"}) {
		t.Errorf("= %v", got)
	}
	if s, _ := call(t, "GET", "/tabs/project/2/tasks", mira, nil); s != 403 {
		t.Errorf("project 2's tasks = %d", s)
	}
}

func TestTabsPrivateHoldsTheViewersTopLevelPersonalTasks(t *testing.T) {
	resetDB(t)
	tasks := getJSON[[]map[string]any](t, login(t, "mira@arcbyte.dev"), "/tabs/private/0/tasks")
	got := names(tasks, func(m map[string]any) string { return m["name"].(string) })
	want := []string{"Buy domain", "Renew passport", "Book dentist", "Pay internet bill", "Read Flutter release notes", "Buy groceries"}
	if !slices.Equal(got, want) {
		t.Fatalf("= %v", got)
	}
	first := tasks[0]
	if first["personal"] != true || first["status"] != "todo" || first["priority"] != 2.0 || first["code"] != nil || first["assigneeId"] != nil || first["parentId"] != nil {
		t.Errorf("first = %v", first)
	}
	// Local (UTC+7) midnight.
	if !regexp.MustCompile(`^\d{4}-\d\d-\d\dT17:00:00Z$`).MatchString(first["dueDate"].(string)) {
		t.Errorf("dueDate = %v", first["dueDate"])
	}
	if _, body := call(t, "GET", "/tabs/private/0/tasks", login(t, "ana@arcbyte.dev"), nil); body != "[]" {
		t.Errorf("Ana's private = %s", body)
	}
}

func TestTabsDivisionHoldsOnlyTasksWithNoProject(t *testing.T) {
	resetDB(t)
	tasks := getJSON[[]task](t, login(t, "mira@arcbyte.dev"), "/tabs/division/1/tasks")
	if got := names(tasks, func(x task) string { return *x.Code }); !slices.Equal(got, []string{"TECH-0001"}) {
		t.Errorf("= %v", got)
	}
}

func TestTabsProjectHoldsItsTopLevelTasks(t *testing.T) {
	resetDB(t)
	mira := login(t, "mira@arcbyte.dev")
	web := getJSON[[]task](t, mira, "/tabs/project/2/tasks")
	if len(web) != 15 {
		t.Fatalf("%d tasks, want 15", len(web))
	}
	for _, x := range web {
		if x.ParentID != nil || x.Personal {
			t.Errorf("%s is a sub-task or personal", *x.Code)
		}
	}
	w := web[0]
	if *w.Code != "TW-0041" || w.Status != "inProgress" || w.Priority != 4 || *w.RequiredProofType != "image" || *w.AssigneeID != 1 {
		t.Errorf("first = %+v", w)
	}
	// 17:00 local.
	if !regexp.MustCompile(`T10:00:00Z$`).MatchString(*w.DueDate) {
		t.Errorf("dueDate = %s", *w.DueDate)
	}
	app := names(getJSON[[]task](t, mira, "/tabs/project/1/tasks"), func(x task) string { return *x.Code })
	if !slices.Equal(app, []string{"TA-0011", "TA-0012", "TA-0013", "TA-0014"}) {
		t.Errorf("tasko-app = %v", app)
	}
}

func TestTabsListMembersWithTheViewerFirst(t *testing.T) {
	resetDB(t)
	budi := login(t, "budi@arcbyte.dev")
	_, body := call(t, "GET", "/tabs/project/2/members", budi, nil)
	var members []member
	json.Unmarshal([]byte(body), &members)
	if first, _ := json.Marshal(members[0]); string(first) != `{"user":{"id":3,"name":"Budi","avatar":null},"role":"member","division":"tech"}` {
		t.Errorf("first = %s", first)
	}
	ids := names(members, func(m member) string { return fmt.Sprint(m.User.ID) })
	if !slices.Equal(ids, []string{"3", "1", "2", "4", "5", "6", "7"}) {
		t.Errorf("ids = %v", ids)
	}
	if members[1].Role != "owner" {
		t.Errorf("Mira's role = %s", members[1].Role)
	}
	mira := login(t, "mira@arcbyte.dev")
	division := getJSON[[]member](t, mira, "/tabs/division/1/members")
	if second, _ := json.Marshal(division[1]); string(second) != `{"user":{"id":2,"name":"Ana","avatar":null},"role":"admin","division":"tech"}` {
		t.Errorf("division's second = %s", second)
	}
	if _, body := call(t, "GET", "/tabs/private/0/members", mira, nil); body != "[]" {
		t.Errorf("private = %s", body)
	}
}

func TestTabsSendEachMembersOwnDivisionOrNull(t *testing.T) {
	resetDB(t)
	mustExec(t, "DELETE FROM division_members WHERE user_id = 5")
	members := getJSON[[]member](t, login(t, "budi@arcbyte.dev"), "/tabs/project/2/members")
	for _, m := range members {
		switch m.User.ID {
		case 2:
			if m.Division == nil || *m.Division != "tech" {
				t.Errorf("Ana's division = %v", m.Division)
			}
		case 5:
			if m.Division != nil {
				t.Errorf("Dimas's division = %v, want null", *m.Division)
			}
		}
	}
}

func TestTabsAre403ForADivisionOrProjectTheViewerIsNotIn(t *testing.T) {
	resetDB(t)
	mustExec(t, "INSERT INTO divisions (id, prefix, name, slug) VALUES (2, 'OPS', 'ops', 'ops')")
	mustExec(t, "INSERT INTO projects (id, name, creator_id, division_id) VALUES (3, 'secret', 2, 2)")
	mira := login(t, "mira@arcbyte.dev")
	for _, path := range []string{"/tabs/division/2/tasks", "/tabs/division/2/members", "/tabs/project/3/tasks", "/tabs/project/3/members"} {
		if s, _ := call(t, "GET", path, mira, nil); s != 403 {
			t.Errorf("%s = %d", path, s)
		}
	}
}

func TestTabsAre403ForAnArchivedProjectOrADeletedDivision(t *testing.T) {
	resetDB(t)
	mira := login(t, "mira@arcbyte.dev")
	mustExec(t, "UPDATE projects SET status = 'archived' WHERE id = 1")
	for _, path := range []string{"/tabs/project/1/tasks", "/tabs/project/1/members"} {
		if s, _ := call(t, "GET", path, mira, nil); s != 403 {
			t.Errorf("%s = %d", path, s)
		}
	}
	mustExec(t, "UPDATE divisions SET deleted_at = UTC_TIMESTAMP() WHERE id = 1")
	if got := names(getJSON[[]tab](t, mira, "/tabs"), func(x tab) string { return x.Kind }); !slices.Equal(got, []string{"private"}) {
		t.Errorf("kinds = %v", got)
	}
	for _, path := range []string{"/tabs/division/1/tasks", "/tabs/division/1/members", "/tabs/project/2/tasks"} {
		if s, _ := call(t, "GET", path, mira, nil); s != 403 {
			t.Errorf("%s = %d", path, s)
		}
	}
}

func TestTabsPrivateIsOnlyID0(t *testing.T) {
	resetDB(t)
	mira := login(t, "mira@arcbyte.dev")
	for _, path := range []string{"/tabs/private/5/tasks", "/tabs/private/5/members"} {
		if s, _ := call(t, "GET", path, mira, nil); s != 404 {
			t.Errorf("%s = %d", path, s)
		}
	}
	// Hono's route patterns: another kind, or an id that isn't digits, is no route.
	for _, path := range []string{"/tabs/team/1/tasks", "/tabs/project/x/tasks", "/tabs/project/-1/members"} {
		if s, body := call(t, "GET", path, mira, nil); s != 404 || body != "404 Not Found" {
			t.Errorf("%s = %d %q", path, s, body)
		}
	}
}

func TestTabsSendADateOnlyDueDateAsMidnightUTC(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE personal_tasks SET due_date = '2026-10-12' WHERE id = 1")
	tasks := getJSON[[]task](t, login(t, "mira@arcbyte.dev"), "/tabs/private/0/tasks")
	if *tasks[0].DueDate != "2026-10-12T00:00:00Z" {
		t.Errorf("dueDate = %s", *tasks[0].DueDate)
	}
}

func TestTabsNeedAToken(t *testing.T) {
	resetDB(t)
	if s, _ := call(t, "GET", "/tabs", "nope", nil); s != 401 {
		t.Errorf("= %d", s)
	}
}

func TestISO(t *testing.T) {
	for in, want := range map[string]string{
		"2026-12-09 02:00:00":       "2026-12-09T02:00:00Z",
		"2026-12-09":                "2026-12-09T00:00:00Z",
		"2026-12-09T02:00:00Z":      "2026-12-09T02:00:00Z",
		"2026-12-09T02:00:00+07:00": "2026-12-09T02:00:00+07:00",
	} {
		if got := iso(&in); *got != want {
			t.Errorf("iso(%s) = %s, want %s", in, *got, want)
		}
	}
	if iso(nil) != nil {
		t.Error("iso(nil) is not nil")
	}
}

// --- on the variants: empty-home, tabs-cancelled, cases, variants-sql ---

func TestTabsIndraHasPrivateAndDesignAndNothingInEither(t *testing.T) {
	seedVariants(t)
	indra := login(t, "indra@arcbyte.dev")
	tabs := getJSON[[]tab](t, indra, "/tabs")
	if got := names(tabs, func(x tab) string { return x.Kind + "/" + x.Name }); !slices.Equal(got, []string{"private/private", "division/design"}) {
		t.Fatalf("= %v", got)
	}
	for _, x := range tabs {
		path := fmt.Sprintf("/tabs/%s/%d/tasks", x.Kind, x.ID)
		if _, body := call(t, "GET", path, indra, nil); body != "[]" {
			t.Errorf("%s = %s", path, body)
		}
	}
}

func TestTabsLeaveOutACancelledProjectButItsTasksStillAnswer(t *testing.T) {
	_, _, idOf := seedVariants(t)
	mira := login(t, "mira@arcbyte.dev")
	var projects []string
	for _, x := range getJSON[[]tab](t, mira, "/tabs") {
		if x.Kind == "project" {
			projects = append(projects, x.Name)
		}
	}
	if slices.Contains(projects, "legacy-cms") {
		t.Error("the cancelled legacy-cms is in /tabs")
	}
	for _, p := range []string{"tasko-web", "tasko-app", "old-site"} {
		if !slices.Contains(projects, p) {
			t.Errorf("%s is missing from %v", p, projects)
		}
	}
	if s, _ := call(t, "GET", fmt.Sprintf("/tabs/project/%d/tasks", idOf("projects", "legacy-cms")), mira, nil); s != 200 {
		t.Errorf("legacy-cms's tasks = %d", s)
	}
	if got := names(getJSON[[]tab](t, mira, "/tabs"), tabName); !slices.Contains(got, "tech") || !slices.Contains(got, "tasko-web") {
		t.Errorf("Mira's tabs = %v", got)
	}
}

func TestTabsOnTheCasesMiraSeesHerTabsAndNoneOfTheHidden(t *testing.T) {
	resetDB(t)
	conn, err := testDB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := execSeed(t.Context(), conn, "cases.sql"); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	mira := login(t, "mira@arcbyte.dev")
	got := names(getJSON[[]tab](t, mira, "/tabs"), tabName)
	if want := []string{"private", "tech", "ops", "tasko-app", "tasko-web", "ops-site", "ops-wiki", "contracts"}; !slices.Equal(got, want) {
		t.Errorf("= %v, want %v", got, want)
	}
	if _, body := call(t, "GET", "/tabs", login(t, "indah@arcbyte.dev"), nil); body != `[{"kind":"private","id":0,"name":"private","role":null,"divisionId":null}]` {
		t.Errorf("Indah = %s", body)
	}
	members := getJSON[[]member](t, mira, "/tabs/project/3/members")
	if slices.Contains(names(members, func(m member) string { return m.User.Name }), "Hadi") {
		t.Error("Hadi, inactive, is listed")
	}
	// The bell has every type, and an actor who no longer exists reads "Someone".
	texts := names(getJSON[[]notification](t, mira, "/notifications"), func(n notification) string { return n.Text })
	for _, want := range []string{"Hadi sent Install wifi for review", "Ana approved Sign vendor contract", "Someone assigned you Review NDA template"} {
		if !slices.Contains(texts, want) {
			t.Errorf("no %q in %v", want, texts)
		}
	}
}

// --- the activity writer (activity.test.ts, logRow) ---

func activityRows(t *testing.T) []map[string]any {
	t.Helper()
	rows, err := testDB.Query("SELECT actor_id, action, target_user_id FROM activity_logs ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var actor int64
		var action string
		var target *int64
		rows.Scan(&actor, &action, &target)
		out = append(out, map[string]any{"actor": actor, "action": action, "target": target})
	}
	return out
}

var anaEntry = logEntry{Actor: user{ID: 2, Name: "Ana"}, Action: "x", SubjectType: "task", SubjectID: 1, SubjectLabel: "Set up CI", DivisionID: 1, ProjectID: ptr(int64(1))}

func TestActivityAGuardedRowFollowsTheStatementBefore(t *testing.T) {
	resetDB(t)
	miss, err := testDB.Exec("UPDATE tasks SET name = 'y' WHERE id = 999")
	if err != nil {
		t.Fatal(err)
	}
	if wrote, err := logIfOne(testDB, miss, anaEntry, anaEntry); wrote || err != nil {
		t.Errorf("after a miss: wrote %v, %v", wrote, err)
	}
	if n := len(activityRows(t)); n != 0 {
		t.Errorf("%d rows after a miss", n)
	}
	hit, err := testDB.Exec("UPDATE tasks SET name = 'y' WHERE id = 1")
	if err != nil {
		t.Fatal(err)
	}
	if wrote, err := logIfOne(testDB, hit, anaEntry, anaEntry); !wrote || err != nil {
		t.Errorf("after a hit: wrote %v, %v", wrote, err)
	}
	if n := len(activityRows(t)); n != 2 {
		t.Errorf("%d rows after a hit, want 2", n)
	}
}

func TestActivityActingOnYourselfHasNoTarget(t *testing.T) {
	resetDB(t)
	e := anaEntry
	e.TargetUserID = ptr(int64(2))
	if err := logActivity(testDB, e); err != nil {
		t.Fatal(err)
	}
	e.TargetUserID = ptr(int64(3))
	e.Changes = map[string]any{"name": "x"}
	if err := logActivity(testDB, e); err != nil {
		t.Fatal(err)
	}
	rows := activityRows(t)
	if rows[0]["target"].(*int64) != nil || *rows[1]["target"].(*int64) != 3 {
		t.Errorf("targets = %v, %v", rows[0]["target"], *rows[1]["target"].(*int64))
	}
	if c := one[string](t, "SELECT changes FROM activity_logs WHERE id = 2"); c != `{"name":"x"}` {
		t.Errorf("changes = %s", c)
	}
}

func TestActivityWhoOpensALog(t *testing.T) {
	resetDB(t)
	for _, c := range []struct {
		kind   string
		id, me int64
		want   bool
	}{
		{"division", 1, 2, true},  // Ana, tech's admin
		{"division", 1, 1, false}, // Mira, a member
		{"project", 2, 1, true},   // Mira owns tasko-web
		{"project", 1, 1, false},  // a member of tasko-app
		{"project", 1, 2, true},   // Ana, its person-in-charge
	} {
		if got, err := opensLog(testDB, c.kind, c.id, c.me); err != nil || got != c.want {
			t.Errorf("%s %d as %d = %v %v, want %v", c.kind, c.id, c.me, got, err, c.want)
		}
	}
}
