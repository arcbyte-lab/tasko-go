package main

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
)

// Comments, reviews and deadline requests on a team task.

func (s *server) addComment(c fiber.Ctx) error {
	me := viewer(c)
	t, err := s.liveTask(c)
	if err != nil {
		return err
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	text, ok := b.str("body")
	if !ok || strings.TrimSpace(text) == "" {
		return bad("body must be a non-empty string")
	}
	text = strings.TrimSpace(text)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("INSERT INTO comments (task_id, user_id, comment, created_at, updated_at) VALUES (?, ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())", t.ID, me.ID, text)
	if err != nil {
		return err
	}
	commentID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if err := logActivity(tx, taskLog(me, t, t.Name, "comment.added", t.AssigneeID, struct {
		Body string `json:"body"`
	}{text})); err != nil {
		return err
	}
	var createdAt string
	if err := tx.QueryRow("SELECT created_at FROM comments WHERE id = ?", commentID).Scan(&createdAt); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return c.Status(201).JSON(commentOut{Author: person{me.ID, me.Name, s.avatarURL(c, me.ID, me.Avatar)}, Body: text, CreatedAt: iso(&createdAt)})
}

// reviewTask: approve → done, reject → back to in progress (0004). The first
// decision wins (0005).
func (s *server) reviewTask(c fiber.Ctx) error {
	me := viewer(c)
	t, err := s.liveTask(c)
	if err != nil {
		return err
	}
	if ok, err := s.isReviewer(t, me.ID); err != nil {
		return err
	} else if !ok {
		return fail(403, "Only a reviewer can decide this task")
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	var approve bool
	if raw := string(b["approve"]); raw == "true" || raw == "false" {
		approve = raw == "true"
	} else {
		return bad("approve must be true or false")
	}
	var reason *string
	if !b.nullish("reason") {
		r, ok := b.str("reason")
		if !ok {
			return bad("reason must be a string")
		}
		if r = strings.TrimSpace(r); r != "" {
			reason = &r
		}
	}
	if approve {
		if err := s.assertSubtasksDone("tasks", t.ID, "done"); err != nil {
			return err
		}
	}
	to, also, decision, action := "in_progress", "completed_date = NULL, review_date = NULL", "rejected", "task.rejected"
	if approve {
		to, also, decision, action = "done", "completed_date = UTC_TIMESTAMP()", "approved", "task.approved"
	}
	changes := newObject()
	changes.set("status", []any{"review", to})
	if reason != nil {
		changes.set("reason", *reason)
	}
	// One transaction: the status moves only out of review, and the review
	// row is written only if it did.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE tasks SET status = ?, "+also+", updated_at = UTC_TIMESTAMP() WHERE id = ? AND status = 'review'", to, t.ID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fail(409, "This task is not waiting for review")
	}
	if _, err := tx.Exec(`INSERT INTO task_reviews (task_id, reviewer_id, decision, reason, created_at, updated_at)
		VALUES (?, ?, ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())`, t.ID, me.ID, decision, reason); err != nil {
		return err
	}
	if err := logActivity(tx, taskLog(me, t, t.Name, action, t.AssigneeID, changes)); err != nil {
		return err
	}
	row, err := taskByID(tx, teamTaskColumns, "tasks", t.ID)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if row.AssigneeID != nil {
		notify(s.db, []int64{*row.AssigneeID}, "task_reviewed", notificationData{ActorID: me.ID, TaskID: &row.ID, TaskName: &row.Name, Approved: &approve})
	}
	return c.JSON(row)
}

func (s *server) requestDeadline(c fiber.Ctx) error {
	me := viewer(c)
	t, err := s.liveTask(c)
	if err != nil {
		return err
	}
	reviewer, err := s.isReviewer(t, me.ID)
	if err != nil {
		return err
	}
	if !eqInt(t.AssigneeID, &me.ID) || reviewer {
		return fail(403, "Only the assignee, when not a reviewer, can ask for more time")
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	newDue, err := dbDate(b["newDue"], "newDue")
	if err != nil {
		return err
	}
	reason, ok := b.str("reason")
	if !ok || strings.TrimSpace(reason) == "" {
		return bad("reason must be a non-empty string")
	}
	reason = strings.TrimSpace(reason)
	// Only open tasks can be overdue (0004), and an extension moves the date later.
	if t.Status != "waiting" && t.Status != "in_progress" {
		return fail(422, "Only an open task can get more time")
	}
	current := dbTime(time.Now())
	if t.DueDate != nil {
		current = *t.DueDate
	}
	if newDue <= current {
		return fail(422, "newDue must be later than the current due date")
	}
	changes := newObject()
	changes.set("dueDate", []any{strOrNil(iso(t.DueDate)), strOrNil(iso(&newDue))})
	changes.set("reason", reason)
	// One pending request per task; the guard is in the insert so a double
	// tap can't add a second.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO task_deadline_requests (task_id, requester_id, current_due_date, requested_due_date, reason, status, created_at, updated_at)
		SELECT id, ?, due_date, ?, ?, 'pending', UTC_TIMESTAMP(), UTC_TIMESTAMP() FROM tasks
		WHERE id = ? AND NOT EXISTS (SELECT 1 FROM task_deadline_requests WHERE task_id = ? AND status = 'pending')`, me.ID, newDue, reason, t.ID, t.ID)
	if err != nil {
		return err
	}
	if ok, err := logIfOne(tx, res, taskLog(me, t, t.Name, "deadline.requested", nil, changes)); err != nil {
		return err
	} else if !ok {
		var one int
		if err := s.db.QueryRow("SELECT 1 FROM tasks WHERE id = ?", t.ID).Scan(&one); errors.Is(err, sql.ErrNoRows) {
			return fail(404, "No such task")
		}
		return fail(409, "A request for this task is already pending")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return c.SendStatus(204)
}
