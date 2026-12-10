package main

import (
	"fmt"
	"regexp"
	"slices"
	"testing"
)

// --- the bell (notifications.test.ts, notification-targets.test.ts) ---

// bellSetup is notifications.test.ts's: Ana assigns Mira "First", an hour
// ago, then "Second", and Budi "For Budi". There the tasks are created
// through the API (v2-A31); here notify writes what that route writes.
func bellSetup(t *testing.T) {
	t.Helper()
	resetDB(t)
	assign := func(to int64, name string) {
		notify(testDB, []int64{to}, "task_assigned", notificationData{ActorID: 2, TaskID: ptr(int64(1)), TaskName: &name})
	}
	assign(1, "First")
	mustExec(t, "UPDATE notifications SET created_at = UTC_TIMESTAMP() - INTERVAL 1 HOUR")
	assign(1, "Second")
	assign(3, "For Budi")
}

func ptr[T any](v T) *T { return &v }

func bell(t *testing.T, token string) []notification {
	t.Helper()
	return getJSON[[]notification](t, token, "/notifications")
}

func TestBellShowsOnlyTheViewersNotificationsNewestFirst(t *testing.T) {
	bellSetup(t)
	got := names(bell(t, login(t, "mira@arcbyte.dev")), func(n notification) string { return n.Text })
	if !slices.Equal(got, []string{"Ana assigned you Second", "Ana assigned you First"}) {
		t.Errorf("= %v", got)
	}
}

func TestBellMarksOneReadAndRefusesSomeoneElses(t *testing.T) {
	bellSetup(t)
	mira := login(t, "mira@arcbyte.dev")
	mine := bell(t, mira)
	newest, older := mine[0], mine[1]
	if s, _ := call(t, "POST", "/notifications/"+newest.ID+"/read", mira, nil); s != 204 {
		t.Errorf("read = %d", s)
	}
	after := bell(t, mira)
	if after[0].ReadAt == nil || !regexp.MustCompile(`Z$`).MatchString(*after[0].ReadAt) || after[1].ReadAt != nil {
		t.Errorf("after = %+v", after)
	}
	// Read again: still a 204, as in D1 (the row matched).
	if s, _ := call(t, "POST", "/notifications/"+newest.ID+"/read", mira, nil); s != 204 {
		t.Errorf("read again = %d", s)
	}
	budi := login(t, "budi@arcbyte.dev")
	budis := bell(t, budi)[0]
	if s, _ := call(t, "POST", "/notifications/"+budis.ID+"/read", mira, nil); s != 404 {
		t.Errorf("Budi's, as Mira = %d", s)
	}
	if bell(t, budi)[0].ReadAt != nil {
		t.Error("Budi's was read")
	}
	if older.ReadAt != nil {
		t.Error("the older one was read")
	}
}

func TestBellShowsAnUnknownTypeAsTheTypeItself(t *testing.T) {
	bellSetup(t)
	mustExec(t, `INSERT INTO notifications (id, type, notifiable_type, notifiable_id, data, created_at, updated_at)
		VALUES ('x', 'toString', 'user', 1, '{"actorId":2}', UTC_TIMESTAMP() + INTERVAL 1 MINUTE, UTC_TIMESTAMP())`)
	if got := bell(t, login(t, "mira@arcbyte.dev"))[0].Text; got != "toString" {
		t.Errorf("= %q", got)
	}
}

func TestBellShowsTheNewest100(t *testing.T) {
	bellSetup(t)
	for i := range 105 {
		mustExec(t, `INSERT INTO notifications (id, type, notifiable_type, notifiable_id, data, created_at, updated_at)
			VALUES (?, 'task_assigned', 'user', 1, '{"actorId":2,"taskName":"t"}', UTC_TIMESTAMP(), UTC_TIMESTAMP())`, fmt.Sprintf("n%d", i))
	}
	got := bell(t, login(t, "mira@arcbyte.dev"))
	if len(got) != 100 {
		t.Fatalf("%d, want 100", len(got))
	}
	// Ties in the same second go newest first, as D1's rowid order does.
	if got[0].ID != "n104" || got[1].ID != "n103" {
		t.Errorf("first = %s, %s; want n104, n103", got[0].ID, got[1].ID)
	}
}

func TestBellMarksAllOfTheViewersReadAndNobodyElses(t *testing.T) {
	bellSetup(t)
	mira := login(t, "mira@arcbyte.dev")
	if s, _ := call(t, "POST", "/notifications/read-all", mira, nil); s != 204 {
		t.Errorf("= %d", s)
	}
	for _, n := range bell(t, mira) {
		if n.ReadAt == nil {
			t.Errorf("%s is unread", n.Text)
		}
	}
	if bell(t, login(t, "budi@arcbyte.dev"))[0].ReadAt != nil {
		t.Error("Budi's was read")
	}
}

func TestNotifySkipsTheActorAndRepeats(t *testing.T) {
	resetDB(t)
	name := "x"
	notify(testDB, []int64{2, 3, 3, 1}, "task_assigned", notificationData{ActorID: 2, TaskName: &name})
	got := column[int64](t, "SELECT notifiable_id FROM notifications ORDER BY seq")
	if !slices.Equal(got, []int64{3, 1}) {
		t.Errorf("= %v, want 3 then 1", got)
	}
	if data := one[string](t, "SELECT data FROM notifications LIMIT 1"); data != `{"actorId":2,"taskName":"x"}` {
		t.Errorf("data = %s", data)
	}
}

func TestNotifyAFailedWriteDoesNotFail(t *testing.T) {
	resetDB(t)
	mustExec(t, "RENAME TABLE notifications TO notifications_off")
	defer mustExec(t, "RENAME TABLE notifications_off TO notifications")
	notify(testDB, []int64{3}, "task_assigned", notificationData{ActorID: 2}) // logged, not a panic
}

func TestBellOnTheVariants(t *testing.T) {
	_, _, idOf := seedVariants(t)
	mira := bell(t, login(t, "mira@arcbyte.dev"))
	ids := names(mira, func(n notification) string { return n.ID })
	if !slices.Equal(ids, []string{"n-assigned", "n-review-requested", "n-yesterday", "n-reviewed", "n-added"}) {
		t.Errorf("Mira's = %v", ids)
	}
	if mira[1].Text != "Budi sent Check the onboarding screenshots for review" {
		t.Errorf("second = %q", mira[1].Text)
	}
	unread := 0
	for _, n := range mira {
		if n.ReadAt == nil {
			unread++
		}
	}
	if unread != 2 {
		t.Errorf("%d unread, want 2", unread)
	}
	// Each carries its target (notification-targets.test.ts).
	targets := map[string][2]any{}
	for _, n := range mira {
		var task, project any
		if n.TaskID != nil {
			task = int(*n.TaskID)
		}
		if n.ProjectID != nil {
			project = int(*n.ProjectID)
		}
		targets[n.ID] = [2]any{task, project}
	}
	want := map[string][2]any{
		"n-assigned":         {idOf("tasks", "web-tomorrow"), nil},
		"n-review-requested": {idOf("tasks", "web-to-review"), nil},
		"n-yesterday":        {idOf("tasks", "web-in-progress"), nil},
		"n-reviewed":         {idOf("tasks", "web-done"), nil},
		"n-added":            {nil, idOf("projects", "tasko-app")},
	}
	if fmt.Sprint(targets) != fmt.Sprint(want) {
		t.Errorf("targets = %v\nwant %v", targets, want)
	}
	// Ana has more than one page of ten, two unread (v2-B11).
	ana := bell(t, login(t, "ana@arcbyte.dev"))
	unread = 0
	for _, n := range ana {
		if n.ReadAt == nil {
			unread++
		}
	}
	if len(ana) <= 10 || unread != 2 {
		t.Errorf("Ana has %d, %d unread", len(ana), unread)
	}
}

func TestBellAnUnknownTypePointsAtNothing(t *testing.T) {
	_, _, idOf := seedVariants(t)
	mustExec(t, `INSERT INTO notifications (id, type, notifiable_type, notifiable_id, data, created_at, updated_at)
		VALUES ('n-odd', 'something_new', 'user', ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())`,
		idOf("users", "mira"), fmt.Sprintf(`{"actorId":%d,"taskId":1,"projectId":1}`, idOf("users", "ana")))
	for _, n := range bell(t, login(t, "mira@arcbyte.dev")) {
		if n.ID == "n-odd" && (n.TaskID != nil || n.ProjectID != nil) {
			t.Errorf("n-odd points at %v %v", n.TaskID, n.ProjectID)
		}
	}
}
