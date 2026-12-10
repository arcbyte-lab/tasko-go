package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Ported from tasko-cloudflare: subtasks.test.ts, detail.test.ts,
// detail-variants.test.ts, review.test.ts, submissions.test.ts,
// read-only.test.ts (the detail), schema-v2.test.ts (the constraints), and
// the cases moved here: notifications.test.ts's producers, activity.test.ts's
// task cases, cases.test.ts's reviews, proofs and extensions,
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

func TestSubtasksAddByTheParentsEditors(t *testing.T) {
	resetDB(t)
	mira, ana := asUser(t, "mira"), asUser(t, "ana")
	s, raw := send(t, mira, "POST", "/tasks/5/subtasks", m{"name": "Check Safari 17"})
	if s != 201 {
		t.Fatalf("= %d %s", s, raw)
	}
	matches(t, taskOut(t, raw), m{"name": "Check Safari 17", "parentId": 5, "assigneeId": 1, "status": "waiting"})
	_, raw = send(t, ana, "POST", "/tasks/5/subtasks", m{"name": "Ask QA", "assigneeId": 3})
	matches(t, taskOut(t, raw), m{"assigneeId": 3})
	if s := status(t, asUser(t, "budi"), "POST", "/tasks/5/subtasks", m{"name": "x"}); s != 403 {
		t.Errorf("not an editor = %d", s)
	}
	mustExec(t, "DELETE FROM project_members WHERE project_id = 2 AND user_id = 7")
	if s := status(t, mira, "POST", "/tasks/5/subtasks", m{"name": "x", "assigneeId": 7}); s != 422 {
		t.Errorf("outsider = %d", s)
	}
}

func TestSubtasksRenameAndReassignNotifyingTheNewAssignee(t *testing.T) {
	resetDB(t)
	s, raw := send(t, asUser(t, "ana"), "PATCH", "/tasks/5/subtasks/21", m{"name": "Keep the return URL", "assigneeId": 3})
	if s != 200 {
		t.Fatalf("= %d %s", s, raw)
	}
	matches(t, taskOut(t, raw), m{"id": 21, "name": "Keep the return URL", "assigneeId": 3})
	if n := one[int64](t, "SELECT notifiable_id FROM notifications WHERE type = 'task_assigned' ORDER BY seq DESC LIMIT 1"); n != 3 {
		t.Errorf("told %d", n)
	}
	if a := one[string](t, "SELECT action FROM activity_logs ORDER BY id DESC LIMIT 1"); a != "subtask.changed" {
		t.Errorf("logged %s", a)
	}
}

func TestSubtasksEditRefusals(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	if s := status(t, asUser(t, "budi"), "PATCH", "/tasks/5/subtasks/21", m{"name": "x"}); s != 403 {
		t.Errorf("non-editor = %d", s)
	}
	if s := status(t, mira, "PATCH", "/tasks/6/subtasks/21", m{"name": "x"}); s != 404 {
		t.Errorf("another task's = %d", s)
	}
	if s := status(t, mira, "PATCH", "/tasks/5/subtasks/21", m{}); s != 400 {
		t.Errorf("nothing = %d", s)
	}
}

func TestSubtasksDeleteArchivesIt(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	if s := status(t, asUser(t, "budi"), "DELETE", "/tasks/5/subtasks/21", nil); s != 403 {
		t.Errorf("non-editor = %d", s)
	}
	if s := status(t, mira, "DELETE", "/tasks/5/subtasks/21", nil); s != 204 {
		t.Errorf("= %d", s)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE id = 21 AND cancelled_date IS NOT NULL"); n != 1 {
		t.Error("not archived")
	}
	ids := names(detailOf(t, mira, "/tasks/5").Subtasks, func(x task) string { return fmt.Sprint(x.ID) })
	if !slices.Equal(ids, []string{"20", "22"}) {
		t.Errorf("detail = %v", ids)
	}
	if s := status(t, mira, "DELETE", "/tasks/5/subtasks/21", nil); s != 404 {
		t.Errorf("again = %d", s)
	}
	send(t, mira, "DELETE", "/tasks/5/subtasks/22", nil)
	// Task 5 asks for an image; a link reaches review without an upload (v2-A18).
	mustExec(t, "UPDATE tasks SET required_proof_type = 'link' WHERE id = 5")
	if s := status(t, mira, "PATCH", "/tasks/5/status", m{"status": "review", "proofUrl": "https://example.com/p"}); s != 200 {
		t.Errorf("no longer held back = %d", s)
	}
}

func TestSubtasksTick(t *testing.T) {
	resetDB(t)
	mira, ana, budi := asUser(t, "mira"), asUser(t, "ana"), asUser(t, "budi")
	if s, got := tick(t, mira, "/tasks/21", "done", nil); s != 200 || got["status"] != "done" {
		t.Errorf("its assignee = %d %v", s, got)
	}
	mustExec(t, "UPDATE tasks SET status = 'waiting', assignee_id = 3 WHERE id = 21") // Budi's sub-task now
	if s, _ := tick(t, ana, "/tasks/21", "done", nil); s != 200 {
		t.Errorf("the parent's creator and reviewer = %d", s)
	}
	mustExec(t, "UPDATE tasks SET assignee_id = 4 WHERE id = 22") // Citra's
	if s, _ := tick(t, budi, "/tasks/22", "done", nil); s != 403 {
		t.Errorf("another member = %d", s)
	}
}

func TestSubtasksFollowTheFullTaskRules(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "UPDATE tasks SET required_proof_type = 'link' WHERE id = 21")
	if s, _ := tick(t, mira, "/tasks/21", "done", nil); s != 422 {
		t.Errorf("done = %d", s)
	}
	if s, _ := tick(t, mira, "/tasks/21", "review", m{"proofUrl": "https://example.com/p"}); s != 200 {
		t.Errorf("review = %d", s)
	}
}

func TestSubtasksTheParentGate(t *testing.T) {
	resetDB(t)
	mira, ana := asUser(t, "mira"), asUser(t, "ana")
	// Task 5 asks for an image; a link reaches review without an upload (v2-A18).
	mustExec(t, "UPDATE tasks SET required_proof_type = 'link' WHERE id = 5")
	review := m{"status": "review", "proofUrl": "https://example.com/p"}
	if s, raw := send(t, mira, "PATCH", "/tasks/5/status", review); s != 409 || raw != "Finish its sub-tasks first" {
		t.Errorf("blocked = %d %q", s, raw)
	}
	mustExec(t, "UPDATE tasks SET status = 'review' WHERE id = 5")
	if s := status(t, ana, "POST", "/tasks/5/reviews", m{"approve": true}); s != 409 {
		t.Errorf("approve = %d", s)
	}
	if s := status(t, ana, "POST", "/tasks/5/reviews", m{"approve": false, "reason": "not yet"}); s != 200 {
		t.Errorf("reject = %d", s)
	}
	mustExec(t, "UPDATE tasks SET status = 'done' WHERE parent_id = 5")
	if s := status(t, mira, "PATCH", "/tasks/5/status", review); s != 200 {
		t.Errorf("once done = %d", s)
	}
	// Personal tasks too.
	for _, c := range []struct {
		path string
		want int
	}{{"/personal-tasks/1/status", 409}, {"/personal-tasks/8/status", 200}, {"/personal-tasks/1/status", 200}} {
		if s := status(t, mira, "PATCH", c.path, m{"status": "done"}); s != c.want {
			t.Errorf("%s = %d, want %d", c.path, s, c.want)
		}
	}
}

func TestSubtasksOfACancelledProjectAreRefused(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "UPDATE projects SET status = 'cancelled' WHERE id = 2")
	for _, c := range []struct {
		method, path string
		body         any
	}{{"POST", "/tasks/5/subtasks", m{"name": "x"}}, {"PATCH", "/tasks/5/subtasks/21", m{"name": "x"}}, {"DELETE", "/tasks/5/subtasks/21", nil}, {"PATCH", "/tasks/21/status", m{"status": "done"}}} {
		if s := status(t, mira, c.method, c.path, c.body); s != 409 {
			t.Errorf("%s %s = %d", c.method, c.path, s)
		}
	}
}

func TestSubtasksPersonalRenameAndDelete(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	_, raw := send(t, mira, "PATCH", "/personal-tasks/1/subtasks/8", m{"name": "Point DNS at Cloudflare"})
	matches(t, taskOut(t, raw), m{"id": 8, "name": "Point DNS at Cloudflare"})
	if s := status(t, asUser(t, "ana"), "PATCH", "/personal-tasks/1/subtasks/8", m{"name": "x"}); s != 404 {
		t.Errorf("Ana = %d", s)
	}
	if s := status(t, mira, "DELETE", "/personal-tasks/1/subtasks/8", nil); s != 204 {
		t.Errorf("delete = %d", s)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM personal_tasks WHERE id = 8"); n != 0 {
		t.Error("still there")
	}
	if s := status(t, mira, "DELETE", "/personal-tasks/2/subtasks/7", nil); s != 404 {
		t.Errorf("another's = %d", s)
	}
}

func TestSubtasksOnTheDetail(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE tasks SET required_proof_type = 'image', assignee_id = 3 WHERE id = 22")
	got := detailOf(t, asUser(t, "mira"), "/tasks/5").Subtasks
	want := [][3]any{{int64(20), "done", int64(1)}, {int64(21), "waiting", int64(1)}, {int64(22), "waiting", int64(3)}}
	for i, w := range want {
		if got[i].ID != w[0] || got[i].Status != w[1] || *got[i].AssigneeID != w[2] {
			t.Errorf("%d = %+v", i, got[i])
		}
	}
	if got[0].RequiredProofType != nil || *got[2].RequiredProofType != "image" {
		t.Error("proof rules")
	}
}

// --- detail.test.ts ---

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

func TestCommentsAddOneAndShowItInTheDetail(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	s, raw := send(t, mira, "POST", "/tasks/1/comments", m{"body": " On it. "})
	if s != 201 || !strings.HasPrefix(raw, `{"author":{"id":1,"name":"Mira","avatar":null},"body":"On it.","createdAt":"`) {
		t.Errorf("= %d %s", s, raw)
	}
	if got := names(detailOf(t, mira, "/tasks/1").Comments, func(c commentOut) string { return c.Body }); !slices.Equal(got, []string{"On it."}) {
		t.Errorf("detail = %v", got)
	}
}

func TestCommentsWithNoTextShowAsAnEmptyString(t *testing.T) {
	resetDB(t)
	mustExec(t, "INSERT INTO comments (task_id, user_id, comment, created_at, updated_at) VALUES (1, 2, NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP())")
	if got := names(detailOf(t, asUser(t, "mira"), "/tasks/1").Comments, func(c commentOut) string { return c.Body }); !slices.Equal(got, []string{""}) {
		t.Errorf("= %q", got)
	}
}

func TestCommentsRefusals(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	if s := status(t, mira, "POST", "/tasks/1/comments", m{"body": "  "}); s != 400 {
		t.Errorf("blank = %d", s)
	}
	if s := status(t, mira, "POST", "/tasks/1/comments", json.RawMessage("null")); s != 400 {
		t.Errorf("null = %d", s)
	}
	if s := status(t, mira, "POST", "/personal-tasks/1/comments", m{"body": "hi"}); s != 404 {
		t.Errorf("personal = %d", s)
	}
	mustExec(t, "DELETE FROM project_members WHERE project_id = 1 AND user_id = 1")
	if s := status(t, mira, "POST", "/tasks/1/comments", m{"body": "hi"}); s != 403 {
		t.Errorf("outsider = %d", s)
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

func reviewRows(t *testing.T) []string {
	return column[string](t, "SELECT CONCAT_WS('|', task_id, reviewer_id, decision, IFNULL(reason, 'null')) FROM task_reviews ORDER BY id")
}

func TestReviewApprove(t *testing.T) {
	resetDB(t)
	s, raw := send(t, asUser(t, "mira"), "POST", "/tasks/12/reviews", m{"approve": true})
	if s != 200 {
		t.Fatalf("= %d %s", s, raw)
	}
	got := taskOut(t, raw)
	matches(t, got, m{"id": 12, "status": "done"})
	if !strings.HasSuffix(fmt.Sprint(got["completedAt"]), "Z") {
		t.Errorf("completedAt = %v", got["completedAt"])
	}
	if r := reviewRows(t); !slices.Equal(r, []string{"12|1|approved|null"}) {
		t.Errorf("rows = %v", r)
	}
}

func TestReviewReject(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE tasks SET review_date = UTC_TIMESTAMP() WHERE id = 12")
	_, raw := send(t, asUser(t, "mira"), "POST", "/tasks/12/reviews", m{"approve": false, "reason": " Missing the mobile pass "})
	matches(t, taskOut(t, raw), m{"status": "inProgress", "completedAt": nil})
	if r := reviewRows(t); !slices.Equal(r, []string{"12|1|rejected|Missing the mobile pass"}) {
		t.Errorf("rows = %v", r)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE id = 12 AND review_date IS NULL"); n != 1 {
		t.Error("review_date kept")
	}
}

func TestReviewABlankReasonIsNull(t *testing.T) {
	resetDB(t)
	send(t, asUser(t, "mira"), "POST", "/tasks/12/reviews", m{"approve": false, "reason": "   "})
	if r := reviewRows(t); !slices.Equal(r, []string{"12|1|rejected|null"}) {
		t.Errorf("rows = %v", r)
	}
}

func TestReviewTheFirstDecisionWins(t *testing.T) {
	resetDB(t)
	if s := status(t, asUser(t, "mira"), "POST", "/tasks/12/reviews", m{"approve": true}); s != 200 {
		t.Errorf("first = %d", s)
	}
	if s := status(t, asUser(t, "ana"), "POST", "/tasks/12/reviews", m{"approve": true}); s != 409 {
		t.Errorf("second = %d", s)
	}
	if n := len(reviewRows(t)); n != 1 {
		t.Errorf("%d rows", n)
	}
}

func TestReviewTwoReviewersAtTheSameMomentExactlyOneWins(t *testing.T) {
	resetDB(t)
	mira, ana := asUser(t, "mira"), asUser(t, "ana")
	codes := make([]int, 2)
	var wg sync.WaitGroup
	wg.Go(func() { codes[0] = status(t, mira, "POST", "/tasks/12/reviews", m{"approve": true}) })
	wg.Go(func() { codes[1] = status(t, ana, "POST", "/tasks/12/reviews", m{"approve": false}) })
	wg.Wait()
	sort.Ints(codes)
	if !slices.Equal(codes, []int{200, 409}) {
		t.Errorf("= %v", codes)
	}
	if n := len(reviewRows(t)); n != 1 {
		t.Errorf("%d rows", n)
	}
}

func TestReviewANonReviewerGets403(t *testing.T) {
	resetDB(t)
	mira, budi := asUser(t, "mira"), asUser(t, "budi")
	mustExec(t, "UPDATE tasks SET status = 'review' WHERE id = 2") // tasko-app, Mira is a member
	for _, c := range []struct {
		token, path string
		body        m
	}{{mira, "/tasks/2/reviews", m{"approve": true}}, {budi, "/tasks/12/reviews", m{"approve": true}}, {budi, "/tasks/12/reviews", m{"approve": "yes"}}} {
		if s := status(t, c.token, "POST", c.path, c.body); s != 403 {
			t.Errorf("%s %v = %d", c.path, c.body, s)
		}
	}
	if n := len(reviewRows(t)); n != 0 {
		t.Errorf("%d rows", n)
	}
}

func TestReviewNotInReviewIs409AndABadBody400(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	if s := status(t, mira, "POST", "/tasks/5/reviews", m{"approve": true}); s != 409 {
		t.Errorf("not in review = %d", s)
	}
	if s := status(t, mira, "POST", "/tasks/12/reviews", m{"approve": "yes"}); s != 400 {
		t.Errorf("yes = %d", s)
	}
	if s := status(t, mira, "POST", "/tasks/12/reviews", json.RawMessage("null")); s != 400 {
		t.Errorf("null = %d", s)
	}
}

func TestDeadlineRequestAPendingRowWithTheCurrentDueDate(t *testing.T) {
	resetDB(t)
	if s := status(t, asUser(t, "mira"), "POST", "/tasks/1/deadline-requests", m{"newDue": "2099-12-01T10:00:00Z", "reason": "Waiting on runners"}); s != 204 {
		t.Fatalf("= %d", s)
	}
	row := one[string](t, `SELECT CONCAT_WS('|', r.task_id, r.requester_id, r.requested_due_date, r.reason, r.status, r.current_due_date = t.due_date)
		FROM task_deadline_requests r JOIN tasks t ON t.id = r.task_id`)
	if row != "1|1|2099-12-01 10:00:00|Waiting on runners|pending|1" {
		t.Errorf("= %s", row)
	}
}

func TestDeadlineRequestOnlyOpenOnceAndLater(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	mustExec(t, "UPDATE tasks SET status = 'done' WHERE id = 2")
	for _, c := range []struct {
		path string
		body m
		want int
	}{
		{"/tasks/2/deadline-requests", m{"newDue": "2099-12-01T10:00:00Z", "reason": "x"}, 422},
		{"/tasks/1/deadline-requests", m{"newDue": "2020-01-01", "reason": "x"}, 422},
		{"/tasks/1/deadline-requests", m{"newDue": "2099-12-01T10:00:00Z", "reason": "x"}, 204},
		{"/tasks/1/deadline-requests", m{"newDue": "2099-12-02T10:00:00Z", "reason": "x"}, 409},
	} {
		if s := status(t, mira, "POST", c.path, c.body); s != c.want {
			t.Errorf("%s %v = %d, want %d", c.path, c.body, s, c.want)
		}
	}
	if n := one[int](t, "SELECT COUNT(*) FROM task_deadline_requests"); n != 1 {
		t.Errorf("%d rows", n)
	}
}

func TestDeadlineRequestIs403ForAReviewerOrNotTheAssignee(t *testing.T) {
	resetDB(t)
	b := m{"newDue": "2099-12-01T10:00:00Z", "reason": "x"}
	if s := status(t, asUser(t, "mira"), "POST", "/tasks/5/deadline-requests", b); s != 403 {
		t.Errorf("reviewer = %d", s)
	}
	if s := status(t, asUser(t, "budi"), "POST", "/tasks/1/deadline-requests", b); s != 403 {
		t.Errorf("not the assignee = %d", s)
	}
}

func TestDeadlineRequestNeedsADateAndAReason(t *testing.T) {
	resetDB(t)
	mira := asUser(t, "mira")
	for _, b := range []any{m{"newDue": "later", "reason": "x"}, m{"newDue": "2026-02-30", "reason": "x"}, json.RawMessage("null"), m{"newDue": "2099-12-01T10:00:00Z"}} {
		if s := status(t, mira, "POST", "/tasks/1/deadline-requests", b); s != 400 {
			t.Errorf("%v = %d", b, s)
		}
	}
}

// --- schema-v2.test.ts: the constraints (the 0009 backfill was D1's
// migration; tasko-go starts from the schema after it) ---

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
