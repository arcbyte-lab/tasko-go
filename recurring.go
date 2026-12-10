package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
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

type scheduleOut struct {
	ID         int64   `json:"id"`
	DivisionID int64   `json:"divisionId"`
	Name       string  `json:"name"`
	Note       *string `json:"note"`
	Priority   int64   `json:"priority"`
	ProofRule  *string `json:"proofRule"`
	CreatorID  int64   `json:"creatorId"`
	Assignee   *struct {
		ID     int64   `json:"id"`
		Name   *string `json:"name"`
		Avatar *string `json:"avatar"`
	} `json:"assignee"`
	Rule      rule    `json:"rule"`
	Status    string  `json:"status"`
	NextRunAt *string `json:"nextRunAt"`
	RunCount  int64   `json:"runCount"`
	Left      *int64  `json:"left"`
	PausedAt  *string `json:"pausedAt"`
	CreatedAt *string `json:"createdAt"`
}

// out is the schedule as the API sends it; avatar signs the assignee's photo.
func (s *schedule) out(avatar func(int64, *string) *string) scheduleOut {
	o := scheduleOut{ID: s.ID, DivisionID: s.DivisionID, Name: s.Name, Note: s.Description, Priority: s.PriorityLevel, ProofRule: s.RequiredProofType,
		CreatorID: s.CreatorID, Rule: s.rule(), NextRunAt: iso(s.NextRunAt), RunCount: s.RunCount, PausedAt: iso(s.PausedAt), CreatedAt: iso(s.CreatedAt)}
	if s.AssigneeID != nil {
		o.Assignee = &struct {
			ID     int64   `json:"id"`
			Name   *string `json:"name"`
			Avatar *string `json:"avatar"`
		}{*s.AssigneeID, s.AssigneeName, avatar(*s.AssigneeID, s.AssigneeAvatar)}
	}
	// Not started: active, with no occurrence yet.
	switch {
	case s.Status == "Ended":
		o.Status = "ended"
	case s.Status == "Paused":
		o.Status = "paused"
	case s.RunCount == 0:
		o.Status = "notStarted"
	default:
		o.Status = "active"
	}
	if s.EndsAfter != nil {
		left := max(0, *s.EndsAfter-s.RunCount)
		o.Left = &left
	}
	return o
}

var dayPattern = regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)

// readDay reads a date, YYYY-MM-DD, that exists, or null.
func readDay(raw json.RawMessage, field string) (*string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	s, ok := rawString(raw)
	if !ok || !dayPattern.MatchString(s) {
		return nil, bad(field + " must be YYYY-MM-DD or null")
	}
	if _, err := time.Parse("2006-01-02", s); err != nil {
		return nil, bad(field + " must be YYYY-MM-DD or null")
	}
	return &s, nil
}

var dueTimePattern = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// readRule reads the body's `rule`; base fills what an edit leaves out. It
// answers the rule and its startsOn.
func readRule(raw json.RawMessage, base *rule) (rule, *string, error) {
	var b body
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &b) != nil {
		return rule{}, nil, bad("rule must be an object")
	}
	merged := body{}
	if base != nil {
		baseJSON, _ := json.Marshal(base)
		json.Unmarshal(baseJSON, &merged)
	}
	for k, v := range b {
		merged[k] = v
	}
	frequency, ok := merged.str("frequency")
	if _, known := unitOf[frequency]; !ok || !known {
		return rule{}, nil, bad("rule.frequency must be daily, weekly, monthly or yearly")
	}
	every := int64(1)
	if merged.has("every") {
		if every, ok = merged.integer("every"); !ok || every < 1 || every > 999 {
			return rule{}, nil, bad("rule.every must be 1 to 999")
		}
	}
	weekdays := []int64{}
	if merged.has("weekdays") {
		var list []json.RawMessage
		if json.Unmarshal(merged["weekdays"], &list) != nil || merged["weekdays"][0] != '[' {
			return rule{}, nil, bad("rule.weekdays must be ISO weekdays, 1 (Monday) to 7")
		}
		for _, item := range list {
			d, ok := rawInteger(item)
			if !ok || d < 1 || d > 7 {
				return rule{}, nil, bad("rule.weekdays must be ISO weekdays, 1 (Monday) to 7")
			}
			if !slices.Contains(weekdays, d) {
				weekdays = append(weekdays, d)
			}
		}
	}
	dueTime, ok := merged.str("dueTime")
	if !ok || !dueTimePattern.MatchString(dueTime) {
		return rule{}, nil, bad("rule.dueTime must be HH:MM")
	}
	var endsAfter *int64
	if !merged.nullish("endsAfter") {
		n, ok := merged.integer("endsAfter")
		if !ok || n < 1 {
			return rule{}, nil, bad("rule.endsAfter must be at least 1, or null")
		}
		endsAfter = &n
	}
	if !merged.nullish("endsOn") && endsAfter != nil {
		return rule{}, nil, bad("a rule ends on a date or after a count, not both")
	}
	endsOn, err := readDay(merged["endsOn"], "rule.endsOn")
	if err != nil {
		return rule{}, nil, err
	}
	startsOn, err := readDay(merged["startsOn"], "rule.startsOn")
	if err != nil {
		return rule{}, nil, err
	}
	if frequency == "weekly" {
		slices.Sort(weekdays)
	} else {
		weekdays = []int64{}
	}
	return rule{Frequency: frequency, Every: every, Weekdays: weekdays, DueTime: &dueTime, EndsOn: endsOn, EndsAfter: endsAfter}, startsOn, nil
}

func scheduleDaysJSON(r rule) string {
	b, _ := json.Marshal(struct {
		Every    int64   `json:"every"`
		Weekdays []int64 `json:"weekdays"`
	}{r.Every, r.Weekdays})
	return string(b)
}

// scheduleFields is the schedule's own fields in the body; name is required on create.
type scheduleFields struct {
	present    map[string]bool
	name       string
	note       *string
	priority   int64
	proofRule  *string
	assigneeID *int64
}

func readScheduleFields(b body, create bool) (*scheduleFields, error) {
	f := &scheduleFields{present: map[string]bool{}}
	if create && !b.has("name") {
		return nil, bad("name is required")
	}
	if b.has("name") {
		n, ok := b.str("name")
		if !ok || strings.TrimSpace(n) == "" {
			return nil, bad("name must be a non-empty string")
		}
		f.name, f.present["name"] = strings.TrimSpace(n), true
	}
	if b.has("note") {
		if !b.isNull("note") {
			n, ok := b.str("note")
			if !ok {
				return nil, bad("note must be a string or null")
			}
			f.note = &n
		}
		f.present["note"] = true
	}
	if b.has("priority") {
		p, ok := b.integer("priority")
		if !ok || p < 1 || p > 4 {
			return nil, bad("priority must be 1 to 4")
		}
		f.priority, f.present["priority"] = p, true
	}
	if b.has("proofRule") {
		r, err := readProofRule(b["proofRule"])
		if err != nil {
			return nil, err
		}
		f.proofRule, f.present["proofRule"] = r, true
	}
	if b.has("assigneeId") {
		if !b.isNull("assigneeId") {
			a, ok := b.integer("assigneeId")
			if !ok {
				return nil, bad("assigneeId must be a user id or null")
			}
			f.assigneeID = &a
		}
		f.present["assigneeId"] = true
	}
	return f, nil
}

func leadsOnlySchedules() error {
	return fail(403, "Only a division admin or supervisor can change recurring tasks")
}

// scheduleFor is the `:id` schedule, for a division member; with write,
// for one of its leads.
func (srv *server) scheduleFor(c fiber.Ctx, write bool) (*schedule, error) {
	id, err := numParam(c, "id")
	if err != nil {
		return nil, err
	}
	s, err := loadSchedule(srv.db, id)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fail(404, "No such recurring task")
	}
	me := viewer(c).ID
	if err := assertMember(srv.db, "division", s.DivisionID, me); err != nil {
		return nil, err
	}
	if write {
		if lead, err := isLead(srv.db, s.DivisionID, me); err != nil {
			return nil, err
		} else if !lead {
			return nil, leadsOnlySchedules()
		}
	}
	return s, nil
}

// answerSchedule answers the schedule as it now stands.
func (srv *server) answerSchedule(c fiber.Ctx, id int64, status int) error {
	s, err := loadSchedule(srv.db, id)
	if err != nil {
		return err
	}
	return c.Status(status).JSON(s.out(func(id int64, key *string) *string { return srv.avatarURL(c, id, key) }))
}

// listSchedules is a division's schedules: active (not started among them)
// by next run, then paused, then ended.
func (srv *server) listSchedules(c fiber.Ctx) error {
	id, err := numParam(c, "id")
	if err != nil {
		return err
	}
	me := viewer(c).ID
	if err := assertMember(srv.db, "division", id, me); err != nil {
		return err
	}
	rows, err := srv.db.Query("SELECT "+scheduleColumns+` WHERE r.division_id = ? AND r.deleted_at IS NULL
		ORDER BY CASE r.status WHEN 'Active' THEN 0 WHEN 'Paused' THEN 1 ELSE 2 END, r.next_run_at, r.id`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	list := []scheduleOut{}
	for rows.Next() {
		s, err := scanSchedule(rows)
		if err != nil {
			return err
		}
		list = append(list, s.out(func(id int64, key *string) *string { return srv.avatarURL(c, id, key) }))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	lead, err := isLead(srv.db, id, me)
	if err != nil {
		return err
	}
	return c.JSON(struct {
		CanManage bool          `json:"canManage"`
		Schedules []scheduleOut `json:"schedules"`
	}{lead, list})
}

// getSchedule is one schedule and its occurrences, newest first.
func (srv *server) getSchedule(c fiber.Ctx) error {
	s, err := srv.scheduleFor(c, false)
	if err != nil {
		return err
	}
	occurrences, err := queryTasks(srv.db, "SELECT "+teamTaskColumns+" FROM tasks WHERE recurring_task_id = ? AND cancelled_date IS NULL ORDER BY due_date DESC, id DESC", s.ID)
	if err != nil {
		return err
	}
	lead, err := isLead(srv.db, s.DivisionID, viewer(c).ID)
	if err != nil {
		return err
	}
	// The schedule's fields, then canManage and occurrences, as {...toSchedule(s), canManage, occurrences}.
	head, _ := json.Marshal(s.out(func(id int64, key *string) *string { return srv.avatarURL(c, id, key) }))
	tail, _ := json.Marshal(struct {
		CanManage   bool   `json:"canManage"`
		Occurrences []task `json:"occurrences"`
	}{lead, occurrences})
	c.Set("Content-Type", "application/json")
	return c.Send(append(append(head[:len(head)-1], ','), tail[1:]...))
}

// createSchedule makes a schedule and, unless it starts on a later day, its
// first occurrence at once.
func (srv *server) createSchedule(c fiber.Ctx) error {
	id, err := numParam(c, "id")
	if err != nil {
		return err
	}
	me := viewer(c).ID
	if err := assertMember(srv.db, "division", id, me); err != nil {
		return err
	}
	if lead, err := isLead(srv.db, id, me); err != nil {
		return err
	} else if !lead {
		return leadsOnlySchedules()
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	f, err := readScheduleFields(b, true)
	if err != nil {
		return err
	}
	r, startsOn, err := readRule(b["rule"], nil)
	if err != nil {
		return err
	}
	if err := assertAssignable(srv.db, "division", id, f.assigneeID); err != nil {
		return err
	}
	now := time.Now()
	later := startsOn != nil && *startsOn > teamDayOf(now)
	from := now
	if later {
		from = midnight(*startsOn)
	}
	slot := firstSlot(r, from)
	if pastEnd(r, slot, 0) {
		return fail(422, "The rule ends before its first task")
	}
	priority := int64(2)
	if f.present["priority"] {
		priority = f.priority
	}
	res, err := srv.db.Exec(`INSERT INTO recurring_tasks (division_id, creator_id, assignee_id, name, description, priority_level, required_proof_type,
			frequency, schedule_days, due_time, status, ends_on, ends_after, run_count, next_run_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'Active', ?, ?, 0, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())`,
		id, me, f.assigneeID, f.name, f.note, priority, f.proofRule, r.Frequency, scheduleDaysJSON(r), *r.DueTime, r.EndsOn, r.EndsAfter, slot)
	if err != nil {
		return err
	}
	newID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	// ponytail: two writes; if the occurrence fails, the schedule waits as not started and the cron makes it.
	if !later {
		s, err := loadSchedule(srv.db, newID)
		if err != nil {
			return err
		}
		if _, err := srv.occur(s, slot, me); err != nil {
			return err
		}
	}
	return srv.answerSchedule(c, newID, 201)
}

// editSchedule changes a schedule. Tasks already created keep their dates
// and details; the change applies from the next one (0024). Before its
// first, the first slot moves with the rule.
func (srv *server) editSchedule(c fiber.Ctx) error {
	s, err := srv.scheduleFor(c, true)
	if err != nil {
		return err
	}
	if s.Status == "Ended" {
		return fail(409, "This recurring task has ended")
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	f, err := readScheduleFields(b, false)
	if err != nil {
		return err
	}
	r, startsOn := s.rule(), (*string)(nil)
	if b.has("rule") {
		base := s.rule()
		if r, startsOn, err = readRule(b["rule"], &base); err != nil {
			return err
		}
	}
	if f.present["assigneeId"] {
		if err := assertAssignable(srv.db, "division", s.DivisionID, f.assigneeID); err != nil {
			return err
		}
	}
	next := s.NextRunAt
	if s.Status == "Active" && s.RunCount == 0 && next != nil {
		day := teamDayOf(fromDB(*next))
		if startsOn != nil {
			day = *startsOn
		}
		from := midnight(day)
		if now := time.Now(); now.After(from) {
			from = now
		}
		slot := firstSlot(r, from)
		next = &slot
	}
	name, note, priority, proofRule, assignee := s.Name, s.Description, s.PriorityLevel, s.RequiredProofType, s.AssigneeID
	if f.present["name"] {
		name = f.name
	}
	if f.present["note"] {
		note = f.note
	}
	if f.present["priority"] {
		priority = f.priority
	}
	if f.present["proofRule"] {
		proofRule = f.proofRule
	}
	if f.present["assigneeId"] {
		assignee = f.assigneeID
	}
	if _, err := srv.db.Exec(`UPDATE recurring_tasks SET name = ?, description = ?, priority_level = ?, required_proof_type = ?, assignee_id = ?,
			frequency = ?, schedule_days = ?, due_time = ?, ends_on = ?, ends_after = ?, next_run_at = ?, updated_at = UTC_TIMESTAMP()
		WHERE id = ?`, name, note, priority, proofRule, assignee, r.Frequency, scheduleDaysJSON(r), *r.DueTime, r.EndsOn, r.EndsAfter, next, s.ID); err != nil {
		return err
	}
	return srv.answerSchedule(c, s.ID, 200)
}

// pauseSchedule: no new tasks until started; its open ones stay.
func (srv *server) pauseSchedule(c fiber.Ctx) error {
	s, err := srv.scheduleFor(c, true)
	if err != nil {
		return err
	}
	if s.Status != "Active" {
		return fail(409, "Only an active recurring task can be paused")
	}
	if _, err := srv.db.Exec(`UPDATE recurring_tasks SET status = 'Paused', paused_at = UTC_TIMESTAMP(), next_run_at = NULL, updated_at = UTC_TIMESTAMP()
		WHERE id = ? AND status = 'Active'`, s.ID); err != nil {
		return err
	}
	return srv.answerSchedule(c, s.ID, 200)
}

// startSchedule picks up at the next slot ahead, with no catch-up: its task
// is created at once (0041).
func (srv *server) startSchedule(c fiber.Ctx) error {
	s, err := srv.scheduleFor(c, true)
	if err != nil {
		return err
	}
	if s.Status != "Paused" {
		return fail(409, "Only a paused recurring task can be started")
	}
	res, err := srv.db.Exec(`UPDATE recurring_tasks SET status = 'Active', paused_at = NULL, updated_at = UTC_TIMESTAMP() WHERE id = ? AND status = 'Paused'`, s.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.Status = "Active"
		if err := srv.runFrom(s, time.Now(), viewer(c).ID); err != nil {
			return err
		}
	}
	return srv.answerSchedule(c, s.ID, 200)
}

// stopSchedule ends it for good; its open tasks stay as one-off tasks, and
// it stays listed as ended (0013, 0031).
func (srv *server) stopSchedule(c fiber.Ctx) error {
	s, err := srv.scheduleFor(c, true)
	if err != nil {
		return err
	}
	if s.Status == "Ended" {
		return fail(409, "This recurring task has already ended")
	}
	if _, err := srv.db.Exec(`UPDATE recurring_tasks SET status = 'Ended', paused_at = NULL, next_run_at = NULL, updated_at = UTC_TIMESTAMP() WHERE id = ?`, s.ID); err != nil {
		return err
	}
	return srv.answerSchedule(c, s.ID, 200)
}

// deleteSchedule removes the schedule and its waiting tasks; started and
// finished ones are kept and unlinked (0024).
func (srv *server) deleteSchedule(c fiber.Ctx) error {
	s, err := srv.scheduleFor(c, true)
	if err != nil {
		return err
	}
	tx, err := srv.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		"DELETE FROM tasks WHERE recurring_task_id = ? AND status = 'waiting'",
		"UPDATE tasks SET recurring_task_id = NULL WHERE recurring_task_id = ?",
		"DELETE FROM recurring_tasks WHERE id = ?",
	} {
		if _, err := tx.Exec(q, s.ID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return c.SendStatus(204)
}

// runDueCommand is `go run . run-due`: the cron, once, now.
func runDueCommand(srv *server) error {
	n, err := srv.runDue(time.Now())
	if err != nil {
		return err
	}
	fmt.Printf("%d recurring tasks made\n", n)
	return nil
}
