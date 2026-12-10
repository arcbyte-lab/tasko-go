package main

import (
	"database/sql"
	"errors"

	"github.com/gofiber/fiber/v3"
)

// Subtasks of team and personal tasks.

type subtaskRow struct {
	id         int64
	name       string
	assigneeID *int64
}

// subtaskOf is the live sub-task `:subId` of the task `:id`: 404 if it isn't
// one of its sub-tasks.
func (s *server) subtaskOf(c fiber.Ctx, parentID int64) (subtaskRow, error) {
	subID, err := numParam(c, "subId")
	if err != nil {
		return subtaskRow{}, err
	}
	var r subtaskRow
	err = s.db.QueryRow("SELECT id, name, assignee_id FROM tasks WHERE id = ? AND parent_id = ? AND cancelled_date IS NULL", subID, parentID).
		Scan(&r.id, &r.name, &r.assigneeID)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fail(404, "No such sub-task")
	}
	return r, err
}

// assertTopLevel: sub-tasks are one level deep.
func (s *server) assertTopLevel(table string, id int64) error {
	var parent *int64
	if err := s.db.QueryRow("SELECT parent_id FROM "+table+" WHERE id = ?", id).Scan(&parent); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if parent != nil {
		return fail(422, "A sub-task cannot have sub-tasks")
	}
	return nil
}

type subtaskChange struct {
	Subtask string `json:"subtask"`
}

func (s *server) addSubtask(c fiber.Ctx) error {
	me := viewer(c)
	parent, err := s.liveTask(c)
	if err != nil {
		return err
	}
	if err := s.assertTopLevel("tasks", parent.ID); err != nil {
		return err
	}
	if err := s.assertParentEditor(parent, me.ID); err != nil {
		return err
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	f, err := readFields(b, "name")
	if err != nil {
		return err
	}
	kind, tabID := parent.tab()
	// An assignee picked in the add row; else the parent's, if still assignable.
	if err := assertAssignable(s.db, kind, tabID, f.assigneeID); err != nil {
		return err
	}
	assignee := f.assigneeID
	if !f.has("assigneeId") && parent.AssigneeID != nil {
		keep, err := isAssignable(s.db, kind, tabID, *parent.AssigneeID)
		if err != nil {
			return err
		}
		if keep {
			assignee = parent.AssigneeID
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	newID, err := insertTeamTask(tx, newTeamTask{divisionID: parent.DivisionID, projectID: parent.ProjectID, parentID: &parent.ID, creatorID: me.ID, assigneeID: assignee},
		&fields{present: []string{"name"}, name: f.name})
	if err != nil {
		return err
	}
	// A sub-task's log is its parent's.
	if err := logActivity(tx, taskLog(me, parent, parent.Name, "subtask.added", nil, subtaskChange{f.name})); err != nil {
		return err
	}
	row, err := taskByID(tx, teamTaskColumns, "tasks", newID)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if row.AssigneeID != nil {
		assigned(s.db, *row.AssigneeID, row, me.ID)
	}
	return c.Status(201).JSON(row)
}

func (s *server) addPersonalSubtask(c fiber.Ctx) error {
	id, _, err := s.ownPersonalTask(c)
	if err != nil {
		return err
	}
	if err := s.assertTopLevel("personal_tasks", id); err != nil {
		return err
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	f, err := readFields(b, "name")
	if err != nil {
		return err
	}
	t, err := s.insertPersonalTask(viewer(c).ID, &id, &fields{present: []string{"name"}, name: f.name})
	if err != nil {
		return err
	}
	return c.Status(201).JSON(t)
}

// editSubtask renames or reassigns a sub-task: the parent's editors (0028).
func (s *server) editSubtask(c fiber.Ctx) error {
	me := viewer(c)
	parent, err := s.liveTask(c)
	if err != nil {
		return err
	}
	if err := s.assertParentEditor(parent, me.ID); err != nil {
		return err
	}
	sub, err := s.subtaskOf(c, parent.ID)
	if err != nil {
		return err
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	all, err := readFields(b)
	if err != nil {
		return err
	}
	f := &fields{name: all.name, assigneeID: all.assigneeID}
	for _, k := range all.present {
		if k == "name" || k == "assigneeId" {
			f.present = append(f.present, k)
		}
	}
	if len(f.present) == 0 {
		return bad("Send name or assigneeId")
	}
	kind, tabID := parent.tab()
	if err := assertAssignable(s.db, kind, tabID, f.assigneeID); err != nil {
		return err
	}
	set, values := setClause(f, false)
	changes := newObject()
	changes.set("subtask", sub.name)
	if f.has("name") {
		changes.set("name", []any{sub.name, f.name})
	}
	if f.has("assigneeId") {
		changes.set("assigneeId", []any{intOrNil(sub.assigneeID), intOrNil(f.assigneeID)})
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE tasks SET "+set+" WHERE id = ?", append(values, sub.id)...)
	if err != nil {
		return err
	}
	if _, err := logIfOne(tx, res, taskLog(me, parent, parent.Name, "subtask.changed", nil, changes)); err != nil {
		return err
	}
	row, err := taskByID(tx, teamTaskColumns, "tasks", sub.id)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if row.AssigneeID != nil && !eqInt(row.AssigneeID, sub.assigneeID) {
		assigned(s.db, *row.AssigneeID, row, me.ID)
	}
	return c.JSON(row)
}

// deleteSubtask: the parent's editors. It is archived (0019), so its
// comments and proofs stay.
func (s *server) deleteSubtask(c fiber.Ctx) error {
	me := viewer(c)
	parent, err := s.liveTask(c)
	if err != nil {
		return err
	}
	if err := s.assertParentEditor(parent, me.ID); err != nil {
		return err
	}
	sub, err := s.subtaskOf(c, parent.ID)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE tasks SET cancelled_date = UTC_TIMESTAMP(), updated_at = UTC_TIMESTAMP() WHERE id = ?", sub.id)
	if err != nil {
		return err
	}
	if _, err := logIfOne(tx, res, taskLog(me, parent, parent.Name, "subtask.deleted", nil, subtaskChange{sub.name})); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return c.SendStatus(204)
}

// editPersonalSubtask: its owner renames it.
func (s *server) editPersonalSubtask(c fiber.Ctx) error {
	id, _, err := s.ownPersonalTask(c)
	if err != nil {
		return err
	}
	subID, err := numParam(c, "subId")
	if err != nil {
		return err
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	f, err := readFields(b, "name")
	if err != nil {
		return err
	}
	res, err := s.db.Exec("UPDATE personal_tasks SET title = ?, updated_at = UTC_TIMESTAMP() WHERE id = ? AND parent_id = ? AND user_id = ?",
		f.name, subID, id, viewer(c).ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fail(404, "No such sub-task")
	}
	row, err := taskByID(s.db, personalTaskColumns, "personal_tasks", subID)
	if err != nil {
		return err
	}
	return c.JSON(row)
}

// deletePersonalSubtask: nothing hangs off a personal task, so it goes.
func (s *server) deletePersonalSubtask(c fiber.Ctx) error {
	id, _, err := s.ownPersonalTask(c)
	if err != nil {
		return err
	}
	subID, err := numParam(c, "subId")
	if err != nil {
		return err
	}
	res, err := s.db.Exec("DELETE FROM personal_tasks WHERE id = ? AND parent_id = ? AND user_id = ?", subID, id, viewer(c).ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fail(404, "No such sub-task")
	}
	return c.SendStatus(204)
}
