package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Ported from tasko-cloudflare: review.test.ts, and detail.test.ts's comments
// and deadline requests.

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

// From create-and-review.test.ts: who reviews.

// variantUser logs in the seed user whose name starts with who.
func variantUser(t *testing.T, who string) string {
	t.Helper()
	return login(t, one[string](t, "SELECT email FROM users WHERE LOWER(name) LIKE ? ORDER BY id LIMIT 1", who+"%"))
}

func variantUserID(t *testing.T, who string) int64 {
	return one[int64](t, "SELECT id FROM users WHERE LOWER(name) LIKE ? ORDER BY id LIMIT 1", who+"%")
}

// inReview: who creates a task in tab path for assignee with a link proof,
// who sends it to review.
func inReview(t *testing.T, who, path, assignee string) int64 {
	t.Helper()
	s, raw := send(t, variantUser(t, who), "POST", path+"/tasks", m{"name": "Check it", "priority": 2, "assigneeId": variantUserID(t, assignee), "proofRule": "link"})
	if s != 201 {
		t.Fatalf("create = %d %s", s, raw)
	}
	id := int64(taskOut(t, raw)["id"].(float64))
	token := variantUser(t, assignee)
	if s := status(t, token, "PATCH", fmt.Sprintf("/tasks/%d/status", id), m{"status": "inProgress"}); s != 200 {
		t.Fatalf("start = %d", s)
	}
	if s, raw := send(t, token, "PATCH", fmt.Sprintf("/tasks/%d/status", id), m{"status": "review", "proofUrl": "https://example.com/p"}); s != 200 {
		t.Fatalf("send = %d %s", s, raw)
	}
	return id
}

func approve(t *testing.T, who string, task int64) int {
	return status(t, variantUser(t, who), "POST", fmt.Sprintf("/tasks/%d/reviews", task), m{"approve": true})
}

func TestWhoReviewsAProjectTaskItsCreatorEvenAsAPlainMember(t *testing.T) {
	seedVariants(t)
	task := inReview(t, "budi", fmt.Sprintf("/tabs/project/%d", idOfName(t, "projects", "tasko-web")), "rangga")
	if s := approve(t, "budi", task); s != 200 {
		t.Errorf("= %d", s)
	}
}

func TestWhoReviewsAProjectTaskThePICOrTheOwner(t *testing.T) {
	seedVariants(t)
	web := idOfName(t, "projects", "tasko-web")
	task := inReview(t, "budi", fmt.Sprintf("/tabs/project/%d", web), "rangga")
	if s := approve(t, "dimas", task); s != 403 {
		t.Errorf("a viewer = %d", s)
	}
	// Dimas made the project, but Mira owns it now: only the owner counts.
	mustExec(t, "UPDATE projects SET creator_id = ? WHERE id = ?", idOfName(t, "users", "Dimas"), web)
	if s := approve(t, "dimas", task); s != 403 {
		t.Errorf("the project creator = %d", s)
	}
	if s := approve(t, "mira", task); s != 200 {
		t.Errorf("the owner = %d", s)
	}
	other := inReview(t, "budi", fmt.Sprintf("/tabs/project/%d", web), "rangga")
	if s := approve(t, "ana", other); s != 200 {
		t.Errorf("the PIC = %d", s)
	}
}

func TestWhoReviewsADivisionTask(t *testing.T) {
	seedVariants(t)
	tech := fmt.Sprintf("/tabs/division/%d", idOfName(t, "divisions", "tech"))
	first := inReview(t, "budi", tech, "mira")
	if s := approve(t, "rangga", first); s != 403 {
		t.Errorf("a member = %d", s)
	}
	if s := approve(t, "citra", first); s != 200 {
		t.Errorf("a supervisor = %d", s)
	}
	second := inReview(t, "budi", tech, "mira")
	if s := approve(t, "budi", second); s != 200 {
		t.Errorf("the creator = %d", s)
	}
}

func TestWhoReviewsTheFirstDecisionCountsSelfReviewIsAllowed(t *testing.T) {
	seedVariants(t)
	task := inReview(t, "mira", fmt.Sprintf("/tabs/project/%d", idOfName(t, "projects", "tasko-web")), "ana")
	if s := approve(t, "ana", task); s != 200 {
		t.Errorf("Ana, PIC and assignee = %d", s)
	}
	if s := approve(t, "mira", task); s != 409 {
		t.Errorf("already decided = %d", s)
	}
}

func TestWhoReviewsEveryReviewerIsToldButNotTheSender(t *testing.T) {
	seedVariants(t)
	inReview(t, "budi", fmt.Sprintf("/tabs/project/%d", idOfName(t, "projects", "tasko-web")), "rangga")
	told := column[string](t, `SELECT u.name FROM notifications n JOIN users u ON u.id = n.notifiable_id
		WHERE n.type = 'task_review_requested' AND n.data LIKE '%Check it%' ORDER BY u.name`)
	if !slices.Equal(told, []string{"Ana", "Budi", "Mira"}) {
		t.Errorf("= %v", told)
	}
}

// --- status.test.ts ---
