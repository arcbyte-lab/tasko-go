package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Ported from tasko-cloudflare: detail.test.ts, detail-variants.test.ts,
// submissions.test.ts, read-only.test.ts (the detail), schema-v2.test.ts (the
// constraints), cases.test.ts's reviews, proofs and extensions,
// tabs-cancelled.test.ts's detail, and project-clone-cancel.test.ts's task writes.

type detailJSON struct {
	Tab                 tabRef       `json:"tab"`
	ReadOnly            bool         `json:"readOnly"`
	Subtasks            []task       `json:"subtasks"`
	Comments            []commentOut `json:"comments"`
	Assignee            *idName      `json:"assignee"`
	Proof               *proofOut    `json:"proof"`
	Proofs              []proofOut   `json:"proofs"`
	Reviewers           []idName     `json:"reviewers"`
	PendingExtension    *string      `json:"pendingExtension"`
	CanReview           bool         `json:"canReview"`
	CanArchive          bool         `json:"canArchive"`
	CanRequestExtension bool         `json:"canRequestExtension"`
	CanViewLog          bool         `json:"canViewLog"`
	Recurring           *scheduleRef `json:"recurring"`
}

func detailOf(t *testing.T, token, path string) detailJSON {
	t.Helper()
	return getJSON[detailJSON](t, token, path+"/detail")
}

type flagSet struct{ review, archive, extension bool }

func flagsOf(t *testing.T, token, path string) flagSet {
	d := detailOf(t, token, path)
	return flagSet{d.CanReview, d.CanArchive, d.CanRequestExtension}
}

// --- subtasks.test.ts (task 5 in tasko-web: Ana, PIC, created it; Mira's;
// sub-tasks 20 done, 21 and 22 waiting, all Mira's) ---

func TestDetailHasItsTabSubtasksCommentsAndAssignee(t *testing.T) {
	resetDB(t)
	mustExec(t, "INSERT INTO comments (task_id, user_id, comment, created_at, deleted_at) VALUES (5, 4, 'gone', UTC_TIMESTAMP(), UTC_TIMESTAMP())")
	d := detailOf(t, asUser(t, "mira"), "/tasks/5")
	if d.Tab != (tabRef{"project", 2, "tasko-web"}) {
		t.Errorf("tab = %+v", d.Tab)
	}
	if got := names(d.Subtasks, func(x task) string { return x.Name }); !slices.Equal(got, []string{"Reproduce on Safari", "Store return URL", "Add redirect test"}) {
		t.Errorf("subtasks = %v", got)
	}
	if got := names(d.Comments, func(c commentOut) string { return c.Author.Name + ": " + c.Body }); !slices.Equal(got, []string{
		"Ana: Only happens on Safari for me. Chrome is fine.", "Budi: Can this ship before Friday's release?"}) {
		t.Errorf("comments = %v", got)
	}
	if !strings.HasSuffix(*d.Comments[0].CreatedAt, "Z") || *d.Assignee != (idName{1, "Mira"}) || d.Proof != nil {
		t.Errorf("= %+v", d)
	}
}

func TestDetailShowsTheLatestProofAndEveryProof(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	d := detailOf(t, mira, "/tasks/12")
	if d.Proof.URL != "https://drive.google.com/file/d/qa-checkout-flow-report/view" || d.Proof.Author != (idName{1, "Mira"}) || !strings.HasSuffix(*d.Proof.CreatedAt, "Z") || len(d.Proofs) != 1 {
		t.Errorf("= %+v", d.Proof)
	}
	mustExec(t, "INSERT INTO proofs (task_id, user_id, file, created_at, updated_at) VALUES (12, 1, 'https://example.com/second', UTC_TIMESTAMP() + INTERVAL 1 MINUTE, UTC_TIMESTAMP())")
	d = detailOf(t, mira, "/tasks/12")
	if got := names(d.Proofs, func(p proofOut) string { return p.URL }); !slices.Equal(got, []string{"https://example.com/second", "https://drive.google.com/file/d/qa-checkout-flow-report/view"}) || d.Proof.URL != "https://example.com/second" {
		t.Errorf("proofs = %v", got)
	}
	if _, raw := call(t, "GET", "/tasks/5/detail", mira, nil); !strings.Contains(raw, `"proof":null,"proofs":[]`) {
		t.Errorf("none = %s", raw)
	}
}

func TestDetailShowsAPendingExtension(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	if d := detailOf(t, mira, "/tasks/1"); d.PendingExtension != nil {
		t.Errorf("= %v", *d.PendingExtension)
	}
	mustExec(t, "INSERT INTO task_deadline_requests (task_id, requester_id, requested_due_date, status) VALUES (1, 1, '2099-12-01 10:00:00', 'pending')")
	if d := detailOf(t, mira, "/tasks/1"); d.PendingExtension == nil || *d.PendingExtension != "2099-12-01T10:00:00Z" {
		t.Errorf("pending = %v", d.PendingExtension)
	}
	mustExec(t, "UPDATE task_deadline_requests SET status = 'approved'")
	if d := detailOf(t, mira, "/tasks/1"); d.PendingExtension != nil {
		t.Error("decided, still pending")
	}
}

func TestDetailFlagsOnTaskoWebWhereMiraIsTheAuthor(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	if f := flagsOf(t, mira, "/tasks/12"); f != (flagSet{true, false, false}) {
		t.Errorf("12 = %+v", f)
	}
	if !flagsOf(t, mira, "/tasks/7").review || flagsOf(t, mira, "/tasks/5").review || !flagsOf(t, mira, "/tasks/20").archive {
		t.Error("7 reviews, 5 not in review, she created 20")
	}
}

func TestDetailFlagsOnTaskoAppWhereMiraIsAMember(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	if f := flagsOf(t, mira, "/tasks/2"); f != (flagSet{false, false, true}) {
		t.Errorf("2 = %+v", f)
	}
	if flagsOf(t, mira, "/tasks/4").extension {
		t.Error("done task offers an extension")
	}
	mustExec(t, "UPDATE tasks SET status = 'review' WHERE id = 2")
	if f := flagsOf(t, mira, "/tasks/2"); f != (flagSet{false, false, false}) {
		t.Errorf("in review = %+v", f)
	}
	if !flagsOf(t, asUser(t, "ana"), "/tasks/2").review {
		t.Error("the PIC can't review")
	}
}

func TestDetailADivisionTaskIsReviewedByItsLeads(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE tasks SET status = 'review' WHERE id = 23")
	mira := asUser(t, "mira")
	if flagsOf(t, mira, "/tasks/23").review {
		t.Error("a member reviews")
	}
	if !flagsOf(t, asUser(t, "ana"), "/tasks/23").review {
		t.Error("the admin can't")
	}
	mustExec(t, "UPDATE division_members SET role_type = 'supervisor' WHERE user_id = 1")
	if !flagsOf(t, mira, "/tasks/23").review {
		t.Error("a supervisor can't")
	}
}

func TestDetailIs403OutsideTheViewersTabsAnd404WhenMissing(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "DELETE FROM project_members WHERE project_id = 1 AND user_id = 1")
	if s := status(t, mira, "GET", "/tasks/1/detail", nil); s != 403 {
		t.Errorf("outside = %d", s)
	}
	if s := status(t, mira, "GET", "/tasks/999/detail", nil); s != 404 {
		t.Errorf("missing = %d", s)
	}
}

func TestDetailOfAPersonalTask(t *testing.T) {
	resetDB(t)
	s, raw := call(t, "GET", "/personal-tasks/1/detail", asUser(t, "mira"), nil)
	if s != 200 || !strings.HasPrefix(raw, `{"tab":{"kind":"private","id":0,"name":"private"},"subtasks":[`) ||
		!strings.HasSuffix(raw, `"comments":[],"assignee":null,"proof":null,"proofs":[],"canReview":false,"canArchive":false,"canRequestExtension":false}`) {
		t.Errorf("= %d %s", s, raw)
	}
	d := decode[detailJSON](t, raw)
	if got := names(d.Subtasks, func(x task) string { return x.Name }); !slices.Equal(got, []string{"Compare registrars", "Set up DNS"}) {
		t.Errorf("subtasks = %v", got)
	}
	if s := status(t, asUser(t, "ana"), "GET", "/personal-tasks/1/detail", nil); s != 404 {
		t.Errorf("Ana = %d", s)
	}
}

func TestOneTaskByIDForALogRow(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	s, raw := call(t, "GET", "/tasks/1", mira, nil)
	if s != 200 {
		t.Fatalf("= %d", s)
	}
	matches(t, taskOut(t, raw), m{"id": 1, "name": "Set up CI", "status": "inProgress", "personal": false})
	if s := status(t, mira, "GET", "/tasks/999", nil); s != 404 {
		t.Errorf("missing = %d", s)
	}
	mustExec(t, "DELETE FROM project_members WHERE project_id = 1 AND user_id = 1")
	if s := status(t, mira, "GET", "/tasks/1", nil); s != 403 {
		t.Errorf("outside = %d", s)
	}
}

// --- detail-variants.test.ts, submissions.test.ts, read-only.test.ts ---

func variantTask(t *testing.T, out *variantsOut, slug string) int64 {
	t.Helper()
	for _, r := range out.fixture.get("tasks").([]any) {
		if o := r.(*object); o.get("slug") == slug {
			return int64(o.get("id").(int))
		}
	}
	t.Fatalf("no task %s", slug)
	return 0
}

func TestDetailVariants(t *testing.T) {
	_, out, _ := seedVariants(t)
	budi := variantUser(t, "budi")
	d := detailOf(t, budi, fmt.Sprintf("/tasks/%d", variantTask(t, out, "web-resubmitted")))
	if got := names(d.Proofs, func(p proofOut) string { return p.Author.Name }); !slices.Equal(got, []string{"Budi", "Budi"}) {
		t.Errorf("proofs by %v", got)
	}
	if got := names(d.Comments, func(c commentOut) string { return c.Author.Name }); !slices.Equal(got, []string{"Ana", "Budi", "Mira"}) {
		t.Errorf("thread = %v", got)
	}
	if r := one[string](t, "SELECT CONCAT(decision, '|', reason) FROM task_reviews WHERE task_id = ?", variantTask(t, out, "web-resubmitted")); !strings.HasPrefix(r, "rejected|") || !strings.Contains(r, "private") {
		t.Errorf("review = %s", r)
	}
	if detailOf(t, budi, fmt.Sprintf("/tasks/%d", variantTask(t, out, "web-extension"))).PendingExtension == nil {
		t.Error("no pending extension")
	}
	parent := detailOf(t, budi, fmt.Sprintf("/tasks/%d", variantTask(t, out, "web-parent")))
	states := map[string]bool{}
	rules := map[bool]bool{}
	for _, s := range parent.Subtasks {
		states[s.Status] = true
		rules[s.RequiredProofType != nil] = true
	}
	if len(states) != 4 || !rules[true] || !rules[false] {
		t.Errorf("sub-tasks: %v, rules %v", states, rules)
	}
}

func TestSubmissionsNewestFirstWithTheirReviews(t *testing.T) {
	_, out, _ := seedVariants(t)
	resubmitted := fmt.Sprintf("/tasks/%d", variantTask(t, out, "web-resubmitted"))
	budi := variantUser(t, "budi")
	p := detailOf(t, budi, resubmitted).Proofs
	if p[0].Kind != "link" || p[0].Review.State != "pending" || p[0].Review.By != nil || p[1].Kind != "link" || p[1].Review.State != "declined" ||
		!strings.Contains(*p[1].Review.Note, "private") || p[1].Review.By.Name != "Ana" {
		t.Errorf("= %+v", p)
	}
	if s := status(t, variantUser(t, "mira"), "POST", resubmitted+"/reviews", m{"approve": true}); s != 200 {
		t.Fatalf("approve = %d", s)
	}
	p = detailOf(t, budi, resubmitted).Proofs
	if p[0].Review.State != "approved" || p[0].Review.By.Name != "Mira" || p[1].Review.State != "declined" {
		t.Errorf("after = %+v", p)
	}
}

// TestSubmissionsALinkStandsInForAnImageProof is gone: since v2-A18 an Image
// task takes an upload (proofs_test.go).

func TestSubmissionsWhoReviewsByName(t *testing.T) {
	_, out, _ := seedVariants(t)
	budi := variantUser(t, "budi")
	for slug, want := range map[string][]string{"web-resubmitted": {"Ana", "Mira"}, "tech-division-review": {"Ana", "Citra"}} {
		got := names(detailOf(t, budi, fmt.Sprintf("/tasks/%d", variantTask(t, out, slug))).Reviewers, func(u idName) string { return u.Name })
		if !slices.Equal(got, want) {
			t.Errorf("%s = %v", slug, got)
		}
	}
}

func TestSubmissionsTheProofRuleInEdit(t *testing.T) {
	_, out, _ := seedVariants(t)
	rule := func(slug string) string {
		return one[string](t, "SELECT IFNULL(required_proof_type, 'null') FROM tasks WHERE id = ?", variantTask(t, out, slug))
	}
	path := func(slug string) string { return fmt.Sprintf("/tasks/%d", variantTask(t, out, slug)) }
	mira, ana, budi := variantUser(t, "mira"), variantUser(t, "ana"), variantUser(t, "budi")
	if s := status(t, mira, "PATCH", path("web-in-progress"), m{"proofRule": "image"}); s != 200 || rule("web-in-progress") != "image" {
		t.Errorf("a reviewer changes it = %d %s", s, rule("web-in-progress"))
	}
	if s := status(t, ana, "PATCH", path("web-in-progress"), m{"proofRule": nil}); s != 200 || rule("web-in-progress") != "null" {
		t.Errorf("and clears it = %d", s)
	}
	if s := status(t, budi, "PATCH", path("web-needs-proof"), m{"name": "Upload release shots", "proofRule": "image"}); s != 200 {
		t.Errorf("the assignee sends it unchanged = %d", s)
	}
	if s := status(t, budi, "PATCH", path("web-needs-proof"), m{"proofRule": "link"}); s != 403 || rule("web-needs-proof") != "image" {
		t.Errorf("the assignee changes it = %d", s)
	}
	if s := status(t, mira, "PATCH", path("web-review"), m{"proofRule": "file"}); s != 409 {
		t.Errorf("in review = %d", s)
	}
	if s := status(t, mira, "PATCH", path("web-in-progress"), m{"proofRule": "video"}); s != 400 {
		t.Errorf("a bad value = %d", s)
	}
	send(t, mira, "PATCH", path("web-in-progress"), m{"proofRule": "file"})
	if c := one[string](t, "SELECT changes FROM activity_logs WHERE action = 'task.proof_rule_changed' ORDER BY id DESC LIMIT 1"); c != `{"proofRule":[null,"file"]}` {
		t.Errorf("logged %s", c)
	}
}

func TestReadOnlyOnTheDetail(t *testing.T) {
	_, out, _ := seedVariants(t)
	mira := variantUser(t, "mira")
	for slug, want := range map[string]bool{"cms-frozen": true, "web-today": false, "tech-division-task": false} {
		if got := detailOf(t, mira, fmt.Sprintf("/tasks/%d", variantTask(t, out, slug))).ReadOnly; got != want {
			t.Errorf("%s = %v", slug, got)
		}
	}
}

// --- review.test.ts (task 12 in review on tasko-web, Mira the author) ---

func TestSchemaProofRuleAndKinds(t *testing.T) {
	resetDB(t)
	for _, r := range []any{"image", "file", "link", nil} {
		mustExec(t, "UPDATE tasks SET required_proof_type = ? WHERE id = 6", r)
	}
	if _, err := testDB.Exec("UPDATE tasks SET required_proof_type = 'photo' WHERE id = 6"); err == nil {
		t.Error("photo accepted on update")
	}
	if _, err := testDB.Exec("INSERT INTO tasks (code, division_id, creator_id, name, status, required_proof_type) VALUES ('TECH-9999', 1, 2, 'x', 'waiting', 'pdf')"); err == nil {
		t.Error("pdf accepted on insert")
	}
	if k := one[string](t, "SELECT kind FROM proofs LIMIT 1"); k != "link" {
		t.Errorf("default kind = %s", k)
	}
	if _, err := testDB.Exec("UPDATE proofs SET kind = 'video'"); err == nil {
		t.Error("video accepted")
	}
	mustExec(t, "UPDATE proofs SET kind = 'image', file_key = 'proofs/7/shot.png' WHERE task_id = 7")
	if k := one[string](t, "SELECT file_key FROM proofs WHERE task_id = 7"); k != "proofs/7/shot.png" {
		t.Errorf("file_key = %s", k)
	}
}

func TestSchemaReviewerIsClearedWhenTheUserIsDeleted(t *testing.T) {
	resetDB(t)
	mustExec(t, "INSERT INTO users (id, name, email, password) VALUES (99, 'Temp', 'temp@arcbyte.dev', 'x')")
	mustExec(t, "UPDATE tasks SET reviewer_id = 99 WHERE id = 7")
	mustExec(t, "DELETE FROM users WHERE id = 99")
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE id = 7 AND reviewer_id IS NULL"); n != 1 {
		t.Error("reviewer kept")
	}
}

func TestSchemaRecurringStatesAndAnAssigneeWhoLeaves(t *testing.T) {
	resetDB(t)
	for _, s := range []string{"Active", "Paused", "Ended"} {
		mustExec(t, "INSERT INTO recurring_tasks (division_id, creator_id, name, frequency, status) VALUES (1, 2, 'Standup notes', 'weekly', ?)", s)
	}
	if _, err := testDB.Exec("INSERT INTO recurring_tasks (division_id, creator_id, name, frequency, status) VALUES (1, 2, 'x', 'weekly', 'Stopped')"); err == nil {
		t.Error("Stopped accepted")
	}
	mustExec(t, "DELETE FROM recurring_tasks")
	mustExec(t, "INSERT INTO users (id, name, email, password) VALUES (98, 'Gone', 'gone@arcbyte.dev', 'x')")
	mustExec(t, "INSERT INTO recurring_tasks (division_id, creator_id, assignee_id, name, frequency) VALUES (1, 2, 98, 'Backup check', 'daily')")
	mustExec(t, "DELETE FROM users WHERE id = 98")
	if r := one[string](t, "SELECT CONCAT(IFNULL(assignee_id, 'null'), '|', status) FROM recurring_tasks"); r != "null|Active" {
		t.Errorf("= %s", r)
	}
}

// --- moved here: notifications.test.ts's producers ---

func TestCasesWhoReviewsAndProofsCommentsAndExtensions(t *testing.T) {
	resetDB(t)
	conn, err := testDB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := execSeed(t.Context(), conn, "cases.sql"); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	mira := asUser(t, "mira")
	for _, id := range []int{40, 41, 42} {
		if s := status(t, mira, "GET", fmt.Sprintf("/tasks/%d/detail", id), nil); s != 403 {
			t.Errorf("hidden %d = %d", id, s)
		}
	}
	if !flagsOf(t, mira, "/tasks/25").review || !flagsOf(t, mira, "/tasks/29").review || flagsOf(t, mira, "/tasks/35").review {
		t.Error("Mira: ops supervisor reviews 25, ops-site PIC reviews 29, ops-wiki member doesn't review 35")
	}
	if !flagsOf(t, asUser(t, "joko"), "/tasks/35").review {
		t.Error("Joko, its PIC, can't review 35")
	}
	if s := status(t, asUser(t, "kiki"), "GET", "/tasks/35/detail", nil); s != 403 {
		t.Errorf("Kiki, its author who left = %d", s)
	}
	wifi := detailOf(t, mira, "/tasks/29")
	if wifi.Proof.URL != "https://photos.example.com/wifi-second-try.jpg" || wifi.Assignee.Name != "Hadi" {
		t.Errorf("wifi = %+v %+v", wifi.Proof, wifi.Assignee)
	}
	if slices.Contains(names(detailOf(t, mira, "/tasks/30").Comments, func(c commentOut) string { return c.Body }), "Deleted, so it never shows.") {
		t.Error("a deleted comment shows")
	}
	if flagsOf(t, mira, "/tasks/27").extension || !flagsOf(t, mira, "/tasks/37").extension {
		t.Error("extension flags: not on her own task under review (27), yes on 37")
	}
	if s := status(t, mira, "POST", "/tasks/36/deadline-requests", m{"newDue": "2099-01-01", "reason": "again"}); s != 409 {
		t.Errorf("a second request = %d", s)
	}
}

func TestCancelledProjectTaskDetailStillAnswersForAMember(t *testing.T) {
	_, out, _ := seedVariants(t)
	if s := status(t, variantUser(t, "mira"), "GET", fmt.Sprintf("/tasks/%d/detail", variantTask(t, out, "cms-frozen")), nil); s != 200 {
		t.Errorf("= %d", s)
	}
}

func TestCancelledProjectRefusesEveryWriteToItsTasks(t *testing.T) {
	seedVariants(t)
	brand := idOfName(t, "projects", "brand-refresh")
	call(t, "POST", fmt.Sprintf("/projects/%d/cancel", brand), asUser(t, "ana"), m{})
	taskID := func(name string) int64 {
		return one[int64](t, "SELECT id FROM tasks WHERE name = ? AND project_id = ?", name, brand)
	}
	inProgress, parent, sub := taskID("Collect brand references"), taskID("Build the landing page"), taskID("Write the hero copy")
	for _, w := range []struct {
		who, method, path string
		body              any
	}{
		{"budi", "PATCH", fmt.Sprintf("/tasks/%d/status", inProgress), m{"status": "done"}},
		{"ana", "PATCH", fmt.Sprintf("/tasks/%d", inProgress), m{"name": "x"}},
		{"budi", "POST", fmt.Sprintf("/tasks/%d/comments", inProgress), m{"body": "hello"}},
		{"ana", "POST", fmt.Sprintf("/tasks/%d/subtasks", parent), m{"name": "x"}},
		{"ana", "PATCH", fmt.Sprintf("/tasks/%d/subtasks/%d", parent, sub), m{"name": "x"}},
		{"ana", "DELETE", fmt.Sprintf("/tasks/%d/subtasks/%d", parent, sub), m{}},
		{"ana", "POST", fmt.Sprintf("/tasks/%d/archive", inProgress), m{}},
		{"citra", "POST", fmt.Sprintf("/tasks/%d/reviews", taskID("Approve the colour palette")), m{"approve": true}},
		{"budi", "POST", fmt.Sprintf("/tasks/%d/deadline-requests", inProgress), m{"newDue": "2027-01-01", "reason": "x"}},
		{"ana", "POST", fmt.Sprintf("/tabs/project/%d/tasks", brand), m{"name": "x", "priority": "medium"}},
	} {
		if s := status(t, asUser(t, w.who), w.method, w.path, w.body); s != 409 {
			t.Errorf("%s %s = %d, want 409", w.method, w.path, s)
		}
	}
	if s := status(t, asUser(t, "budi"), "GET", fmt.Sprintf("/tasks/%d", inProgress), nil); s != 200 {
		t.Errorf("read = %d", s)
	}
}
