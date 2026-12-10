package main

import (
	"database/sql"
	"errors"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Recurring tasks are schedules (0024): a recurring_tasks row that creates
// ordinary tasks, its occurrences, one upcoming at a time. next_run_at is
// when the next one is created: the current one's due date, or, before the
// first (not started), the first slot. Every division member reads them;
// only its leads write (0012). Ported from tasko-cloudflare src/recurring.ts
// and src/repeat.ts.

// teamOffset is the team's clock, UTC+7.
// ponytail: fixed UTC+7, as in the seed; take the zone from the schedule's creator if the team spans zones.
const teamOffset = 7 * time.Hour

const dbLayout = "2006-01-02 15:04:05"

func fromDB(s string) time.Time {
	t, _ := time.Parse(dbLayout, s)
	return t
}

// teamDayOf is the team's day, YYYY-MM-DD, of a UTC instant.
func teamDayOf(t time.Time) string { return t.UTC().Add(teamOffset).Format("2006-01-02") }

// midnight is the instant the team's day starts.
func midnight(day string) time.Time {
	t, _ := time.Parse("2006-01-02", day)
	return t.Add(-teamOffset)
}

// repeatRule is a rule's date steps. count is how many occurrences are left,
// this one included; until is the last team day one may fall on.
type repeatRule struct {
	every    int
	unit     string // day, week, month, year
	weekdays []int64
	until    *string
	count    *int
}

// isoWeekday is 1 (Monday) to 7.
func isoWeekday(t time.Time) int64 {
	if w := t.Weekday(); w != time.Sunday {
		return int64(w)
	}
	return 7
}

// nextDue is the next due date after due (stored UTC text), or "" when the
// rule has run out. Worked out on the team's wall clock, so the time of day
// and the weekday stay put. Month ends clamp: Jan 31 + 1 month is Feb 28.
func nextDue(due string, r repeatRule) string {
	if r.count != nil && *r.count <= 1 {
		return ""
	}
	d := fromDB(due).Add(teamOffset)
	switch {
	case r.unit == "day":
		d = d.AddDate(0, 0, r.every)
	case r.unit == "week" && len(r.weekdays) > 0:
		today := isoWeekday(d)
		later := int64(0)
		for _, w := range r.weekdays {
			if w > today {
				later = w
				break
			}
		}
		// A later weekday this week comes first; past the last, jump every weeks from this Monday.
		if later != 0 {
			d = d.AddDate(0, 0, int(later-today))
		} else {
			d = d.AddDate(0, 0, 7*r.every-int(today-1)+int(r.weekdays[0]-1))
		}
	case r.unit == "week":
		d = d.AddDate(0, 0, 7*r.every)
	default:
		months := r.every
		if r.unit == "year" {
			months = 12 * r.every
		}
		day := d.Day()
		first := time.Date(d.Year(), d.Month()+time.Month(months), 1, d.Hour(), d.Minute(), d.Second(), 0, time.UTC)
		last := time.Date(first.Year(), first.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
		d = first.AddDate(0, 0, min(day, last)-1)
	}
	if r.until != nil && d.Format("2006-01-02") > *r.until {
		return ""
	}
	return d.Add(-teamOffset).Format(dbLayout)
}

var unitOf = map[string]string{"daily": "day", "weekly": "week", "monthly": "month", "yearly": "year"}

func repeatOf(r rule) repeatRule {
	return repeatRule{every: int(r.Every), unit: unitOf[r.Frequency], weekdays: r.Weekdays}
}

func dueClock(r rule) (int, int) {
	h, m, _ := strings.Cut(strOr(r.DueTime), ":")
	hh, _ := strconv.Atoi(h)
	mm, _ := strconv.Atoi(m)
	return hh, mm
}

// firstSlot is the first slot of r at or after from, on the team's clock.
func firstSlot(r rule, from time.Time) string {
	h, m := dueClock(r)
	local := from.UTC().Add(teamOffset)
	d := time.Date(local.Year(), local.Month(), local.Day(), h, m, 0, 0, time.UTC)
	if r.Frequency == "weekly" && len(r.Weekdays) > 0 {
		for !slices.Contains(r.Weekdays, isoWeekday(d)) {
			d = d.AddDate(0, 0, 1)
		}
	}
	slot := d.Add(-teamOffset).Format(dbLayout)
	for fromDB(slot).Before(from.UTC().Truncate(time.Millisecond)) {
		slot = nextDue(slot, repeatOf(r))
	}
	return slot
}

// pastEnd: a slot falls past the end, after N runs, or after the end date
// (a team day).
func pastEnd(r rule, slot string, runCount int64) bool {
	return (r.EndsAfter != nil && runCount >= *r.EndsAfter) || (r.EndsOn != nil && teamDayOf(fromDB(slot)) > *r.EndsOn)
}

// atTime is slot moved to the rule's time on its own team day.
func atTime(slot string, r rule) string {
	h, m := dueClock(r)
	return midnight(teamDayOf(fromDB(slot))).Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute).Format(dbLayout)
}

// nextSlot is the slot after after, at the rule's time now (a change applies
// from the next task), skipping steps already past now: no catch-up (0024).
// It steps from after, so every N weeks keeps its weeks.
func nextSlot(r rule, after string, now time.Time) string {
	step := func(slot string) string { return atTime(nextDue(slot, repeatOf(r)), r) }
	slot := step(after)
	for fromDB(slot).Before(now.UTC().Truncate(time.Millisecond)) {
		slot = step(slot)
	}
	return slot
}

// schedule is a recurring_tasks row, with its assignee's name.
type schedule struct {
	ID                int64
	DivisionID        int64
	CreatorID         int64
	AssigneeID        *int64
	AssigneeName      *string
	AssigneeAvatar    *string
	Name              string
	Description       *string
	PriorityLevel     int64
	RequiredProofType *string
	Frequency         string
	ScheduleDays      *string
	DueTime           *string
	Status            string
	PausedAt          *string
	EndsOn            *string
	EndsAfter         *int64
	RunCount          int64
	NextRunAt         *string
	CreatedAt         *string
}

const scheduleColumns = `r.id, r.division_id, r.creator_id, r.assignee_id, u.name, u.avatar, r.name, r.description, r.priority_level, r.required_proof_type,
	r.frequency, r.schedule_days, r.due_time, r.status, r.paused_at, r.ends_on, r.ends_after, r.run_count, r.next_run_at, r.created_at
	FROM recurring_tasks r LEFT JOIN users u ON u.id = r.assignee_id`

func scanSchedule(row scanner) (*schedule, error) {
	var s schedule
	err := row.Scan(&s.ID, &s.DivisionID, &s.CreatorID, &s.AssigneeID, &s.AssigneeName, &s.AssigneeAvatar, &s.Name, &s.Description, &s.PriorityLevel, &s.RequiredProofType,
		&s.Frequency, &s.ScheduleDays, &s.DueTime, &s.Status, &s.PausedAt, &s.EndsOn, &s.EndsAfter, &s.RunCount, &s.NextRunAt, &s.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &s, err
}

func loadSchedule(db *sql.DB, id int64) (*schedule, error) {
	return scanSchedule(db.QueryRow("SELECT "+scheduleColumns+" WHERE r.id = ?", id))
}

func (s *schedule) rule() rule {
	return ruleOf(s.Frequency, s.ScheduleDays, s.DueTime, s.EndsOn, s.EndsAfter)
}

// occur creates s's occurrence due at slot, and moves the schedule on: one
// more run, and the next is created when this one comes due. The
// occurrence's creator is the schedule's, so it reviews it with the
// division's leads (0040). Only while s is still active and unmoved since
// read, so two runs at once never make the same task twice. It answers the
// task, or nil when s had moved.
func (srv *server) occur(s *schedule, slot string, actorID int64) (*task, error) {
	tx, err := srv.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE recurring_tasks SET run_count = run_count + 1, last_run_at = UTC_TIMESTAMP(), next_run_at = ?, updated_at = UTC_TIMESTAMP()
		WHERE id = ? AND status = 'Active' AND next_run_at <=> ? AND run_count = ?`, slot, s.ID, s.NextRunAt, s.RunCount)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return nil, err
	}
	f := &fields{present: []string{"name", "description", "priority", "dueDate"}, name: s.Name, description: s.Description, priority: s.PriorityLevel, dueDate: &slot}
	id, err := insertTeamTask(tx, newTeamTask{divisionID: s.DivisionID, creatorID: s.CreatorID, assigneeID: s.AssigneeID, requiredProofType: s.RequiredProofType, recurringTaskID: &s.ID}, f)
	if err != nil {
		return nil, err
	}
	t, err := taskByID(tx, teamTaskColumns, "tasks", id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if t.AssigneeID != nil {
		assigned(srv.db, *t.AssigneeID, t, actorID)
	}
	return &t, nil
}

// runDue is the cron (0024), every 15 minutes: each active schedule whose
// next run has passed gets its next task, even if the last isn't done, or
// ends once it has run out. A schedule not started yet makes its first task
// when its start day begins, due at its first slot, so the team sees it
// that morning. It answers how many tasks it made.
func (srv *server) runDue(now time.Time) (int, error) {
	tomorrow := midnight(teamDayOf(now)).Add(24 * time.Hour).Format(dbLayout)
	rows, err := srv.db.Query("SELECT "+scheduleColumns+` WHERE r.status = 'Active' AND r.deleted_at IS NULL AND r.next_run_at IS NOT NULL
		AND (r.next_run_at <= ? OR (r.run_count = 0 AND r.next_run_at < ?)) ORDER BY r.next_run_at, r.id`, now.UTC().Format(dbLayout), tomorrow)
	if err != nil {
		return 0, err
	}
	var due []*schedule
	for rows.Next() {
		s, err := scanSchedule(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		due = append(due, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	made := 0
	for _, s := range due {
		r := s.rule()
		next := *s.NextRunAt
		slot := next
		if !(s.RunCount == 0 && !fromDB(next).Before(now.UTC().Truncate(time.Millisecond))) {
			slot = nextSlot(r, next, now)
		}
		if pastEnd(r, slot, s.RunCount) {
			if _, err := srv.db.Exec(`UPDATE recurring_tasks SET status = 'Ended', next_run_at = NULL, updated_at = UTC_TIMESTAMP()
				WHERE id = ? AND status = 'Active' AND next_run_at <=> ?`, s.ID, next); err != nil {
				return made, err
			}
			continue
		}
		t, err := srv.occur(s, slot, s.CreatorID)
		if err != nil {
			return made, err
		}
		if t != nil {
			made++
		}
	}
	return made, nil
}

// runEvery runs runDue on a ticker, as the Worker's Cron Trigger did every
// 15 minutes. A failed run is logged; the next tick tries again.
func (srv *server) runEvery(every time.Duration) {
	for range time.Tick(every) {
		if n, err := srv.runDue(time.Now()); err != nil {
			log.Printf("runDue: %v", err)
		} else if n > 0 {
			log.Printf("runDue: %d recurring tasks made", n)
		}
	}
}

// runFrom runs s from from: its next occurrence at the next slot, or Ended
// when that falls past its end. Its latest task, if still ahead, already is
// the upcoming one (made before a pause), so it stays the next run and no
// second task is made for its slot.
func (srv *server) runFrom(s *schedule, from time.Time, actorID int64) error {
	var latest *string
	if err := srv.db.QueryRow("SELECT MAX(due_date) FROM tasks WHERE recurring_task_id = ? AND cancelled_date IS NULL", s.ID).Scan(&latest); err != nil {
		return err
	}
	if latest != nil && !fromDB(*latest).Before(from.UTC().Truncate(time.Millisecond)) {
		_, err := srv.db.Exec("UPDATE recurring_tasks SET next_run_at = ?, updated_at = UTC_TIMESTAMP() WHERE id = ?", *latest, s.ID)
		return err
	}
	slot := firstSlot(s.rule(), from)
	if pastEnd(s.rule(), slot, s.RunCount) {
		_, err := srv.db.Exec("UPDATE recurring_tasks SET status = 'Ended', next_run_at = NULL, updated_at = UTC_TIMESTAMP() WHERE id = ?", s.ID)
		return err
	}
	_, err := srv.occur(s, slot, actorID)
	return err
}
