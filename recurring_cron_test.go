package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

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
