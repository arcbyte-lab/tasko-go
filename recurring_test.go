package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Ported from tasko-cloudflare: repeat.test.ts, cron.test.ts,
// recurring.test.ts, and repeat-to-schedules.test.ts's routes and schema
// (its data move tests D1's migration 0011, which tasko-go starts after).

// Wall-clock times are the team's UTC+7, stored as UTC: 09:00 local is
// 02:00Z, 17:00 local is 10:00Z. 2026-10-12 is a Monday.
func at(s string) time.Time {
	t, err := time.Parse("2006-01-02T15:04:05", s)
	if err != nil {
		panic(err)
	}
	return t
}

func dailyAt(r rule) rule {
	if r.Frequency == "" {
		r.Frequency = "daily"
	}
	if r.Every == 0 {
		r.Every = 1
	}
	if r.Weekdays == nil {
		r.Weekdays = []int64{}
	}
	if r.DueTime == nil {
		r.DueTime = ptr("09:00")
	}
	return r
}

func repeatRuleOf(every int, unit string, weekdays []int64) repeatRule {
	return repeatRule{every: every, unit: unit, weekdays: weekdays}
}

// --- repeat.test.ts ---

func TestNextDueStepsDaysWeeksMonthsAndYears(t *testing.T) {
	for _, c := range []struct {
		due  string
		r    repeatRule
		want string
	}{
		{"2026-10-14 02:00:00", repeatRuleOf(3, "day", nil), "2026-10-17 02:00:00"},
		{"2026-10-14 02:00:00", repeatRuleOf(2, "week", nil), "2026-10-28 02:00:00"},
		{"2026-10-14 02:00:00", repeatRuleOf(1, "month", nil), "2026-11-14 02:00:00"},
		{"2026-10-14 02:00:00", repeatRuleOf(1, "year", nil), "2027-10-14 02:00:00"},
		// Month ends clamp: Jan 31 → Feb 28, Feb 29 → Feb 28 next year.
		{"2027-01-31 02:00:00", repeatRuleOf(1, "month", nil), "2027-02-28 02:00:00"},
		{"2028-02-29 02:00:00", repeatRuleOf(1, "year", nil), "2029-02-28 02:00:00"},
		// Weekdays: the next one this week, then every weeks on from this Monday.
		{"2026-10-12 02:00:00", repeatRuleOf(1, "week", []int64{1, 4}), "2026-10-15 02:00:00"},
		{"2026-10-15 02:00:00", repeatRuleOf(1, "week", []int64{1, 4}), "2026-10-19 02:00:00"},
		{"2026-10-15 02:00:00", repeatRuleOf(2, "week", []int64{1, 4}), "2026-10-26 02:00:00"},
		// On the team's day: 06:00 Monday local is still Sunday in UTC.
		{"2026-10-11 23:00:00", repeatRuleOf(1, "week", []int64{1, 3}), "2026-10-13 23:00:00"},
	} {
		if got := nextDue(c.due, c.r); got != c.want {
			t.Errorf("nextDue(%s, %+v) = %s, want %s", c.due, c.r, got, c.want)
		}
	}
}

func TestNextDueStopsAfterTheCountOrPastTheUntilDay(t *testing.T) {
	day := repeatRuleOf(1, "day", nil)
	withCount := func(n int) repeatRule { r := day; r.count = &n; return r }
	until := day
	until.until = ptr("2026-10-15")
	for _, c := range []struct {
		due  string
		r    repeatRule
		want string
	}{
		{"2026-10-14 02:00:00", withCount(1), ""},
		{"2026-10-14 02:00:00", withCount(2), "2026-10-15 02:00:00"},
		{"2026-10-14 02:00:00", until, "2026-10-15 02:00:00"},
		{"2026-10-15 02:00:00", until, ""},
	} {
		if got := nextDue(c.due, c.r); got != c.want {
			t.Errorf("nextDue(%s) = %q, want %q", c.due, got, c.want)
		}
	}
}

// --- recurring.test.ts: firstSlot and pastEnd ---

func TestFirstSlot(t *testing.T) {
	monThu := dailyAt(rule{Frequency: "weekly", Weekdays: []int64{1, 4}})
	for _, c := range []struct {
		r    rule
		from string
		want string
	}{
		{dailyAt(rule{}), "2026-10-12T01:00:00", "2026-10-12 02:00:00"},
		{dailyAt(rule{}), "2026-10-12T03:00:00", "2026-10-13 02:00:00"},
		{monThu, "2026-10-12T05:00:00", "2026-10-15 02:00:00"}, // Mon after 09:00 → Thu
		{monThu, "2026-10-15T20:00:00", "2026-10-19 02:00:00"}, // Fri 03:00 local → next Mon
	} {
		if got := firstSlot(c.r, at(c.from)); got != c.want {
			t.Errorf("firstSlot(%s) = %s, want %s", c.from, got, c.want)
		}
	}
}

func TestPastEnd(t *testing.T) {
	three := dailyAt(rule{EndsAfter: ptr(int64(3))})
	on := dailyAt(rule{EndsOn: ptr("2026-10-12")})
	for _, c := range []struct {
		r    rule
		slot string
		runs int64
		want bool
	}{
		{three, "2026-10-12 02:00:00", 3, true},
		{three, "2026-10-12 02:00:00", 2, false},
		{on, "2026-10-12 16:59:00", 0, false}, // 23:59 local, the same day
		{on, "2026-10-12 17:00:00", 0, true},  // 00:00 local, the next day
	} {
		if got := pastEnd(c.r, c.slot, c.runs); got != c.want {
			t.Errorf("pastEnd(%s, %d) = %v", c.slot, c.runs, got)
		}
	}
}

// --- cron.test.ts: nextSlot ---

func TestNextSlot(t *testing.T) {
	fortnightly := dailyAt(rule{Frequency: "weekly", Every: 2, Weekdays: []int64{5}, DueTime: ptr("17:00")})
	for _, c := range []struct {
		r          rule
		after, now string
		want       string
	}{
		{dailyAt(rule{}), "2026-10-12 02:00:00", "2026-10-12T02:00:00", "2026-10-13 02:00:00"},
		{dailyAt(rule{Frequency: "weekly", Weekdays: []int64{1, 4}}), "2026-10-12 02:00:00", "2026-10-12T02:00:00", "2026-10-15 02:00:00"},
		{fortnightly, "2026-10-16 10:00:00", "2026-10-16T10:00:00", "2026-10-30 10:00:00"},
		// Month ends, and leap days in a year.
		{dailyAt(rule{Frequency: "monthly"}), "2027-01-31 02:00:00", "2027-01-31T02:00:00", "2027-02-28 02:00:00"},
		{dailyAt(rule{Frequency: "yearly"}), "2028-02-29 02:00:00", "2028-02-29T02:00:00", "2029-02-28 02:00:00"},
		// The rule's time now: a change applies from the next task.
		{dailyAt(rule{DueTime: ptr("10:00")}), "2026-10-12 02:00:00", "2026-10-12T02:00:00", "2026-10-13 03:00:00"},
		{dailyAt(rule{DueTime: ptr("06:00")}), "2026-10-12 02:00:00", "2026-10-12T02:00:00", "2026-10-12 23:00:00"}, // the evening before in UTC
		// Past steps are skipped, with no catch-up, keeping every N weeks in step.
		{dailyAt(rule{}), "2026-10-01 02:00:00", "2026-10-12T05:00:00", "2026-10-13 02:00:00"},
		{fortnightly, "2026-10-16 10:00:00", "2026-11-02T00:00:00", "2026-11-13 10:00:00"}, // Oct 30 has passed: Nov 13, not Nov 6
	} {
		if got := nextSlot(c.r, c.after, at(c.now)); got != c.want {
			t.Errorf("nextSlot(%s, now %s) = %s, want %s", c.after, c.now, got, c.want)
		}
	}
}

// --- recurring.test.ts: the routes (Ana, 2, is tech's admin; Mira, 1, and
// Budi, 3, are members) ---

func standup(extra m) m {
	b := m{"name": "Standup notes", "assigneeId": 3, "priority": 2, "rule": m{"frequency": "daily", "dueTime": "09:00"}}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

func createSchedule(t *testing.T, token string, b m) scheduleOut {
	t.Helper()
	s, raw := send(t, token, "POST", "/divisions/1/recurring", b)
	if s != 201 {
		t.Fatalf("create = %d %s", s, raw)
	}
	return decode[scheduleOut](t, raw)
}

type occurrence struct {
	id              int64
	status, dueDate string
	creatorID       int64
}

func occurrencesOf(t *testing.T, id int64) []occurrence {
	t.Helper()
	rows, err := testDB.Query("SELECT id, status, due_date, creator_id FROM tasks WHERE recurring_task_id = ? ORDER BY id", id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []occurrence
	for rows.Next() {
		var o occurrence
		var due *string
		rows.Scan(&o.id, &o.status, &due, &o.creatorID)
		o.dueDate = strOr(due)
		out = append(out, o)
	}
	return out
}

func isoTime(t *testing.T, s *string) time.Time {
	t.Helper()
	if s == nil {
		t.Fatal("no time")
	}
	v, err := time.Parse(time.RFC3339, *s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestRecurringCreateByALead(t *testing.T) {
	resetDB(t)
	before := time.Now().Add(-time.Second)
	s := createSchedule(t, asUser(t, "ana"), standup(nil))
	if s.Name != "Standup notes" || s.Status != "active" || s.RunCount != 1 || s.Assignee == nil || s.Assignee.ID != 3 || *s.Assignee.Name != "Budi" || s.CreatorID != 2 {
		t.Errorf("= %+v", s)
	}
	if r, _ := json.Marshal(s.Rule); string(r) != `{"frequency":"daily","every":1,"weekdays":[],"dueTime":"09:00","endsOn":null,"endsAfter":null}` {
		t.Errorf("rule = %s", r)
	}
	occ := occurrencesOf(t, s.ID)
	if len(occ) != 1 || occ[0].status != "waiting" || occ[0].creatorID != 2 || !fromDB(occ[0].dueDate).Equal(isoTime(t, s.NextRunAt)) {
		t.Errorf("occurrences = %+v, next %v", occ, *s.NextRunAt)
	}
	due := isoTime(t, s.NextRunAt)
	if due.Before(before) || !due.Before(time.Now().Add(24*time.Hour)) {
		t.Errorf("due %v", due)
	}
	data := decode[map[string]any](t, one[string](t, "SELECT data FROM notifications WHERE notifiable_id = 3 AND type = 'task_assigned'"))
	if data["taskId"] != float64(occ[0].id) || data["taskName"] != "Standup notes" {
		t.Errorf("told = %v", data)
	}
}

func TestRecurringCreateStartingOnALaterDay(t *testing.T) {
	resetDB(t)
	start := teamDayOf(time.Now().Add(9 * 24 * time.Hour))
	s := createSchedule(t, asUser(t, "ana"), standup(m{"rule": m{"frequency": "monthly", "every": 3, "dueTime": "10:30", "startsOn": start}}))
	if s.Status != "notStarted" || s.RunCount != 0 || len(occurrencesOf(t, s.ID)) != 0 {
		t.Errorf("= %+v", s)
	}
	if want := at(start + "T10:30:00").Add(-teamOffset); !isoTime(t, s.NextRunAt).Equal(want) {
		t.Errorf("next = %s, want %v", *s.NextRunAt, want)
	}
}

func TestRecurringCreateRefusals(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	if s := status(t, asUser(t, "mira"), "POST", "/divisions/1/recurring", standup(nil)); s != 403 {
		t.Errorf("a member = %d", s)
	}
	for _, r := range []m{{"frequency": "hourly", "dueTime": "09:00"}, {"frequency": "daily", "dueTime": "9am"}, {"frequency": "daily", "dueTime": "09:00", "endsOn": "2027-01-01", "endsAfter": 2}} {
		if s := status(t, ana, "POST", "/divisions/1/recurring", standup(m{"rule": r})); s != 400 {
			t.Errorf("%v = %d", r, s)
		}
	}
	if s := status(t, ana, "POST", "/divisions/1/recurring", standup(m{"name": " "})); s != 400 {
		t.Errorf("a blank name = %d", s)
	}
	mustExec(t, "UPDATE users SET is_active = 0 WHERE id = 3")
	if s := status(t, ana, "POST", "/divisions/1/recurring", standup(nil)); s != 422 {
		t.Errorf("an inactive assignee = %d", s)
	}
	ended := standup(m{"assigneeId": nil, "rule": m{"frequency": "daily", "dueTime": "09:00", "endsOn": teamDayOf(time.Now().Add(-24 * time.Hour))}})
	if s := status(t, ana, "POST", "/divisions/1/recurring", ended); s != 422 {
		t.Errorf("ends before its first = %d", s)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM recurring_tasks"); n != 0 {
		t.Errorf("%d made", n)
	}
}

type scheduleList struct {
	CanManage bool          `json:"canManage"`
	Schedules []scheduleOut `json:"schedules"`
}

type scheduleOne struct {
	scheduleOut
	CanManage   bool   `json:"canManage"`
	Occurrences []task `json:"occurrences"`
}

func TestRecurringEveryMemberReadsOnlyALeadManages(t *testing.T) {
	resetDB(t)
	ana, mira := asUser(t, "ana"), asUser(t, "mira")
	s := createSchedule(t, ana, standup(nil))
	l := getJSON[scheduleList](t, mira, "/divisions/1/recurring")
	if l.CanManage || len(l.Schedules) != 1 || l.Schedules[0].ID != s.ID || l.Schedules[0].Status != "active" {
		t.Errorf("Mira's list = %+v", l)
	}
	if !getJSON[scheduleList](t, ana, "/divisions/1/recurring").CanManage {
		t.Error("Ana can't manage")
	}
	_, raw := call(t, "GET", fmt.Sprintf("/recurring/%d", s.ID), mira, nil)
	o := decode[scheduleOne](t, raw)
	if o.ID != s.ID || o.CanManage || len(o.Occurrences) != 1 || !strings.Contains(raw, `"createdAt":`) || !strings.HasSuffix(strings.Split(raw, `,"canManage"`)[0], `Z"`) {
		t.Errorf("one = %s", raw)
	}
}

func TestRecurringListOrder(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	a := createSchedule(t, ana, standup(m{"name": "A", "rule": m{"frequency": "daily", "dueTime": "09:00", "endsAfter": 4}}))
	b := createSchedule(t, ana, standup(m{"name": "B"}))
	createSchedule(t, ana, standup(m{"name": "C"}))
	send(t, ana, "POST", fmt.Sprintf("/recurring/%d/stop", a.ID), nil)
	send(t, ana, "POST", fmt.Sprintf("/recurring/%d/pause", b.ID), nil)
	l := getJSON[scheduleList](t, ana, "/divisions/1/recurring").Schedules
	if got := names(l, func(s scheduleOut) string { return s.Name + " " + s.Status }); !slices.Equal(got, []string{"C active", "B paused", "A ended"}) {
		t.Errorf("= %v", got)
	}
	if l[2].Left == nil || *l[2].Left != 3 {
		t.Errorf("left = %v", l[2].Left)
	}
}

func TestRecurringOccurrencesNewestFirstAndTheirDetail(t *testing.T) {
	resetDB(t)
	ana, mira := asUser(t, "ana"), asUser(t, "mira")
	s := createSchedule(t, ana, standup(m{"rule": m{"frequency": "weekly", "weekdays": []int{1, 3, 5}, "dueTime": "09:00"}}))
	mustExec(t, "UPDATE tasks SET due_date = due_date - INTERVAL 7 DAY WHERE recurring_task_id = ?", s.ID)
	mustExec(t, `INSERT INTO tasks (code, division_id, creator_id, assignee_id, name, status, due_date, recurring_task_id)
		VALUES ('TECH-0900', 1, 2, 3, 'Standup notes', 'waiting', UTC_TIMESTAMP() + INTERVAL 1 DAY, ?)`, s.ID)
	occ := getJSON[scheduleOne](t, ana, fmt.Sprintf("/recurring/%d", s.ID)).Occurrences
	if len(occ) != 2 || *occ[0].Code != "TECH-0900" || !strings.HasPrefix(*occ[1].Code, "TECH-") {
		t.Fatalf("= %+v", occ)
	}
	d := detailOf(t, mira, fmt.Sprintf("/tasks/%d", occ[1].ID))
	if d.Recurring == nil || d.Recurring.ID != s.ID || d.Recurring.Name != "Standup notes" {
		t.Errorf("recurring = %+v", d.Recurring)
	}
	got, _ := json.Marshal(d.Recurring.Rule)
	want, _ := json.Marshal(s.Rule)
	if string(got) != string(want) {
		t.Errorf("rule = %s, want %s", got, want)
	}
	if r := names(d.Reviewers, func(u idName) string { return u.Name }); !slices.Equal(r, []string{"Ana"}) {
		t.Errorf("reviewers = %v", r)
	}
	if detailOf(t, mira, "/tasks/1").Recurring != nil {
		t.Error("task 1 names a schedule")
	}
}

func TestRecurringOutsideTheDivisionIs403AndNoSuchScheduleIs404(t *testing.T) {
	resetDB(t)
	ana, mira := asUser(t, "ana"), asUser(t, "mira")
	s := createSchedule(t, ana, standup(nil))
	mustExec(t, "DELETE FROM division_members WHERE user_id = 1")
	for _, path := range []string{fmt.Sprintf("/recurring/%d", s.ID), "/divisions/1/recurring"} {
		if c := status(t, mira, "GET", path, nil); c != 403 {
			t.Errorf("%s = %d", path, c)
		}
	}
	if c := status(t, ana, "GET", "/recurring/999", nil); c != 404 {
		t.Errorf("missing = %d", c)
	}
}

func TestRecurringChangeAppliesFromTheNextTask(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	s := createSchedule(t, ana, standup(nil))
	before := occurrencesOf(t, s.ID)[0]
	_, raw := send(t, ana, "PATCH", fmt.Sprintf("/recurring/%d", s.ID), m{"name": "Daily standup", "rule": m{"dueTime": "10:00"}, "assigneeId": nil})
	changed := decode[scheduleOut](t, raw)
	if changed.Name != "Daily standup" || changed.Assignee != nil || *changed.NextRunAt != *s.NextRunAt || changed.Rule.Frequency != "daily" || *changed.Rule.DueTime != "10:00" {
		t.Errorf("= %s", raw)
	}
	after := occurrencesOf(t, s.ID)[0]
	if after.dueDate != before.dueDate || one[string](t, "SELECT name FROM tasks WHERE id = ?", after.id) != "Standup notes" {
		t.Errorf("the task created changed: %+v", after)
	}
}

func TestRecurringBeforeItsFirstTaskTheFirstSlotMovesWithTheRule(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	s := createSchedule(t, ana, standup(m{"rule": m{"frequency": "daily", "dueTime": "09:00", "startsOn": teamDayOf(time.Now().Add(5 * 24 * time.Hour))}}))
	_, raw := send(t, ana, "PATCH", fmt.Sprintf("/recurring/%d", s.ID), m{"rule": m{"dueTime": "14:00"}})
	moved := decode[scheduleOut](t, raw)
	if d := isoTime(t, moved.NextRunAt).Sub(isoTime(t, s.NextRunAt)); d != 5*time.Hour {
		t.Errorf("moved %v", d)
	}
}

func TestRecurringChangeRefusals(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	s := createSchedule(t, ana, standup(nil))
	path := fmt.Sprintf("/recurring/%d", s.ID)
	if c := status(t, asUser(t, "mira"), "PATCH", path, m{"name": "x"}); c != 403 {
		t.Errorf("a member = %d", c)
	}
	send(t, ana, "POST", path+"/stop", nil)
	if c := status(t, ana, "PATCH", path, m{"name": "x"}); c != 409 {
		t.Errorf("ended = %d", c)
	}
}

func TestRecurringPauseAndStart(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	s := createSchedule(t, ana, standup(nil))
	path := fmt.Sprintf("/recurring/%d", s.ID)
	_, raw := send(t, ana, "POST", path+"/pause", nil)
	paused := decode[scheduleOut](t, raw)
	if paused.Status != "paused" || paused.NextRunAt != nil || paused.PausedAt == nil {
		t.Errorf("paused = %s", raw)
	}
	if c := status(t, ana, "POST", path+"/pause", nil); c != 409 {
		t.Errorf("pause again = %d", c)
	}
	// Paused a while: its task's day has passed.
	mustExec(t, "UPDATE tasks SET due_date = UTC_TIMESTAMP() - INTERVAL 1 DAY WHERE recurring_task_id = ?", s.ID)
	_, raw = send(t, ana, "POST", path+"/start", nil)
	started := decode[scheduleOut](t, raw)
	if started.Status != "active" || started.RunCount != 2 || started.PausedAt != nil || isoTime(t, started.NextRunAt).Before(time.Now().Add(-time.Second)) {
		t.Errorf("started = %s", raw)
	}
	if n := len(occurrencesOf(t, s.ID)); n != 2 {
		t.Errorf("%d tasks", n)
	}
	if c := status(t, ana, "POST", path+"/start", nil); c != 409 {
		t.Errorf("start again = %d", c)
	}
}

func TestRecurringStartKeepsATaskAlreadyAhead(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	s := createSchedule(t, ana, standup(nil))
	ahead := occurrencesOf(t, s.ID)[0]
	path := fmt.Sprintf("/recurring/%d", s.ID)
	send(t, ana, "POST", path+"/pause", nil)
	_, raw := send(t, ana, "POST", path+"/start", nil)
	started := decode[scheduleOut](t, raw)
	if started.Status != "active" || started.RunCount != 1 || !isoTime(t, started.NextRunAt).Equal(fromDB(ahead.dueDate)) || len(occurrencesOf(t, s.ID)) != 1 {
		t.Errorf("= %s", raw)
	}
}

func TestRecurringStartEndsItWhenItHasRunOut(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	s := createSchedule(t, ana, standup(m{"rule": m{"frequency": "daily", "dueTime": "09:00", "endsAfter": 1}}))
	path := fmt.Sprintf("/recurring/%d", s.ID)
	send(t, ana, "POST", path+"/pause", nil)
	mustExec(t, "UPDATE tasks SET due_date = UTC_TIMESTAMP() - INTERVAL 1 DAY WHERE recurring_task_id = ?", s.ID)
	_, raw := send(t, ana, "POST", path+"/start", nil)
	if got := decode[scheduleOut](t, raw); got.Status != "ended" || got.NextRunAt != nil || got.RunCount != 1 {
		t.Errorf("= %s", raw)
	}
}

func TestRecurringStopEndsItForGood(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	s := createSchedule(t, ana, standup(nil))
	path := fmt.Sprintf("/recurring/%d", s.ID)
	_, raw := send(t, ana, "POST", path+"/stop", nil)
	if got := decode[scheduleOut](t, raw); got.Status != "ended" || got.NextRunAt != nil {
		t.Errorf("= %s", raw)
	}
	if occ := occurrencesOf(t, s.ID); len(occ) != 1 || occ[0].status != "waiting" {
		t.Errorf("its task = %+v", occ)
	}
	for _, c := range []struct {
		token, path string
		want        int
	}{{ana, path + "/stop", 409}, {ana, path + "/start", 409}, {asUser(t, "mira"), path + "/stop", 403}} {
		if got := status(t, c.token, "POST", c.path, nil); got != c.want {
			t.Errorf("%s = %d, want %d", c.path, got, c.want)
		}
	}
}

func TestRecurringDelete(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	s := createSchedule(t, ana, standup(nil))
	waiting := occurrencesOf(t, s.ID)[0]
	for _, st := range []string{"in_progress", "done"} {
		mustExec(t, "INSERT INTO tasks (code, division_id, creator_id, name, status, recurring_task_id) VALUES (?, 1, 2, 'Standup notes', ?, ?)", fmt.Sprintf("TECH-09%d", len(st)), st, s.ID)
	}
	path := fmt.Sprintf("/recurring/%d", s.ID)
	if c := status(t, asUser(t, "mira"), "DELETE", path, nil); c != 403 {
		t.Errorf("a member = %d", c)
	}
	if c := status(t, ana, "DELETE", path, nil); c != 204 {
		t.Errorf("= %d", c)
	}
	if c := status(t, ana, "GET", path, nil); c != 404 {
		t.Errorf("after = %d", c)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM tasks WHERE id = ?", waiting.id); n != 0 {
		t.Error("the waiting task stayed")
	}
	if kept := column[string](t, "SELECT CONCAT(status, '|', IFNULL(recurring_task_id, 'null')) FROM tasks WHERE name = 'Standup notes' ORDER BY status"); !slices.Equal(kept, []string{"done|null", "in_progress|null"}) {
		t.Errorf("kept = %v", kept)
	}
}

// --- cron.test.ts: runDue ---

type scheduleRow struct {
	status    string
	runCount  int64
	nextRunAt *string
}

func scheduleState(t *testing.T, id int64) scheduleRow {
	t.Helper()
	var r scheduleRow
	if err := testDB.QueryRow("SELECT status, run_count, next_run_at FROM recurring_tasks WHERE id = ?", id).Scan(&r.status, &r.runCount, &r.nextRunAt); err != nil {
		t.Fatal(err)
	}
	return r
}

// comeDue makes the current task come due an hour ago, as if time had passed.
func comeDue(t *testing.T, id int64) {
	mustExec(t, "UPDATE tasks SET due_date = UTC_TIMESTAMP() - INTERVAL 1 HOUR WHERE recurring_task_id = ?", id)
	mustExec(t, "UPDATE recurring_tasks SET next_run_at = UTC_TIMESTAMP() - INTERVAL 1 HOUR WHERE id = ?", id)
}

func runDueNow(t *testing.T, now time.Time) int {
	t.Helper()
	n, err := testServer.runDue(now)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func cronSchedule(t *testing.T, ana string, r m, assignee any) scheduleOut {
	rr := m{"frequency": "daily", "dueTime": "09:00"}
	for k, v := range r {
		rr[k] = v
	}
	return createSchedule(t, ana, m{"name": "Standup notes", "assigneeId": assignee, "rule": rr})
}

func byDue(t *testing.T, id int64) []occurrence {
	occ := occurrencesOf(t, id)
	slices.SortFunc(occ, func(a, b occurrence) int { return strings.Compare(a.dueDate, b.dueDate) })
	return occ
}

func TestCronMakesTheNextTaskOnceTheCurrentOneComesDue(t *testing.T) {
	resetDB(t)
	s := cronSchedule(t, asUser(t, "ana"), nil, 3)
	if n := runDueNow(t, time.Now()); n != 0 {
		t.Errorf("nothing is due yet: %d", n)
	}
	comeDue(t, s.ID)
	if n := runDueNow(t, time.Now()); n != 1 {
		t.Fatalf("made %d", n)
	}
	occ := byDue(t, s.ID)
	old, next := occ[0], occ[1]
	if !fromDB(next.dueDate).After(time.Now()) || next.creatorID != 2 || old.id >= next.id {
		t.Errorf("next = %+v, old %+v", next, old)
	}
	if st := scheduleState(t, s.ID); st.status != "Active" || st.runCount != 2 || *st.nextRunAt != next.dueDate {
		t.Errorf("schedule = %+v", st)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM notifications WHERE notifiable_id = 3 AND type = 'task_assigned'"); n != 2 {
		t.Errorf("told %d", n)
	}
	if n := runDueNow(t, time.Now()); n != 0 {
		t.Errorf("then %d more", n)
	}
}

func TestCronTwoRunsAtOnceMakeOneTask(t *testing.T) {
	resetDB(t)
	s := cronSchedule(t, asUser(t, "ana"), nil, 3)
	comeDue(t, s.ID)
	var made [2]int
	var wg sync.WaitGroup
	for i := range made {
		wg.Go(func() { made[i] = runDueNow(t, time.Now()) })
	}
	wg.Wait()
	if made[0]+made[1] != 1 || len(occurrencesOf(t, s.ID)) != 2 {
		t.Errorf("made %v, %d tasks", made, len(occurrencesOf(t, s.ID)))
	}
}

func TestCronEndsAScheduleThatHasRunOutAndLeavesPausedAndEndedOnesAlone(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	once := cronSchedule(t, ana, m{"endsAfter": 1}, 3)
	paused := cronSchedule(t, ana, nil, 3)
	stopped := cronSchedule(t, ana, nil, 3)
	send(t, ana, "POST", fmt.Sprintf("/recurring/%d/pause", paused.ID), nil)
	send(t, ana, "POST", fmt.Sprintf("/recurring/%d/stop", stopped.ID), nil)
	for _, s := range []scheduleOut{once, paused, stopped} {
		comeDue(t, s.ID)
	}
	if n := runDueNow(t, time.Now()); n != 0 {
		t.Errorf("made %d", n)
	}
	if st := scheduleState(t, once.ID); st.status != "Ended" || st.runCount != 1 || st.nextRunAt != nil {
		t.Errorf("once = %+v", st)
	}
	if st := scheduleState(t, paused.ID); st.status != "Paused" {
		t.Errorf("paused = %+v", st)
	}
	for _, s := range []scheduleOut{once, paused, stopped} {
		if n := len(occurrencesOf(t, s.ID)); n != 1 {
			t.Errorf("%d: %d tasks", s.ID, n)
		}
	}
}

func TestCronANotStartedScheduleMakesItsFirstTaskWhenItsDayBegins(t *testing.T) {
	resetDB(t)
	start := teamDayOf(time.Now().Add(24 * time.Hour))
	s := cronSchedule(t, asUser(t, "ana"), m{"startsOn": start}, nil)
	morning := midnight(start).Add(time.Minute)
	if n := runDueNow(t, morning.Add(-2*time.Minute)); n != 0 {
		t.Errorf("the evening before: %d", n)
	}
	if n := runDueNow(t, morning); n != 1 {
		t.Fatalf("that morning: %d", n)
	}
	first := byDue(t, s.ID)[0]
	if first.dueDate != start+" 02:00:00" {
		t.Errorf("due %s", first.dueDate)
	}
	if st := scheduleState(t, s.ID); st.runCount != 1 || *st.nextRunAt != first.dueDate {
		t.Errorf("schedule = %+v", st)
	}
	if n := runDueNow(t, morning.Add(time.Hour)); n != 0 {
		t.Errorf("again: %d", n)
	}
}

func TestCronAfterAChangeOfTimeTheNextTaskTakesTheNewTime(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	s := cronSchedule(t, ana, nil, 3)
	send(t, ana, "PATCH", fmt.Sprintf("/recurring/%d", s.ID), m{"rule": m{"dueTime": "14:30"}})
	comeDue(t, s.ID)
	runDueNow(t, time.Now())
	if next := byDue(t, s.ID)[1]; next.dueDate[11:] != "07:30:00" {
		t.Errorf("due %s", next.dueDate)
	}
}

// --- repeat-to-schedules.test.ts: nothing left of the old repeat ---

func TestNothingLeftOfTheOldRepeat(t *testing.T) {
	resetDB(t)
	ana := asUser(t, "ana")
	for _, c := range []struct{ method, path string }{{"GET", "/divisions/1/repeating"}, {"GET", "/series/23"}, {"DELETE", "/series/23"}} {
		if s := status(t, ana, c.method, c.path, nil); s != 404 {
			t.Errorf("%s %s = %d", c.method, c.path, s)
		}
	}
	cols := column[string](t, "SELECT column_name FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'tasks'")
	for _, gone := range []string{"repeat", "repeat_ended", "series_id"} {
		if slices.Contains(cols, gone) {
			t.Errorf("tasks still has %s", gone)
		}
	}
}
