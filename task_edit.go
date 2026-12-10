package main

import "github.com/gofiber/fiber/v3"

// Creating, editing and archiving team and personal tasks.

func (s *server) createTask(c fiber.Ctx) error {
	kind, id, err := tabParams(c)
	if err != nil {
		return err
	}
	me := viewer(c)
	if err := assertMember(s.db, kind, id, me.ID); err != nil {
		return err
	}
	if kind == "project" {
		if err := assertProjectOpen(s.db, &id); err != nil {
			return err
		}
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	f, err := readFields(b, "name", "priority")
	if err != nil {
		return err
	}
	proofRule, err := readProofRule(b["proofRule"])
	if err != nil {
		return err
	}
	if kind == "private" {
		if f.assigneeID != nil {
			return noAssignee()
		}
		if proofRule != nil {
			return bad("A private task takes no proof rule")
		}
		t, err := s.insertPersonalTask(me.ID, nil, f)
		if err != nil {
			return err
		}
		return c.Status(201).JSON(t)
	}
	if err := assertAssignable(s.db, kind, id, f.assigneeID); err != nil {
		return err
	}
	divisionID := id
	var projectID *int64
	if kind == "project" {
		projectID = &id
		if err := s.db.QueryRow("SELECT division_id FROM projects WHERE id = ?", id).Scan(&divisionID); err != nil {
			return err
		}
	}
	// One transaction, so the task never exists without its log row.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	newID, err := insertTeamTask(tx, newTeamTask{divisionID: divisionID, projectID: projectID, creatorID: me.ID, assigneeID: f.assigneeID, requiredProofType: proofRule}, f)
	if err != nil {
		return err
	}
	if err := logActivity(tx, logEntry{Actor: me, Action: "task.created", SubjectType: "task", SubjectID: newID, SubjectLabel: f.name,
		DivisionID: divisionID, ProjectID: projectID, TargetUserID: f.assigneeID, Changes: f.object()}); err != nil {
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

// editTask: the assignee, the creator and the reviewers edit a team task;
// only the creator and reviewers reassign it, or change its date or proof rule.
func (s *server) editTask(c fiber.Ctx) error {
	me := viewer(c)
	t, err := s.liveTask(c)
	if err != nil {
		return err
	}
	lead := t.CreatorID == me.ID
	if !lead {
		if lead, err = s.isReviewer(t, me.ID); err != nil {
			return err
		}
	}
	if !lead && !eqInt(t.AssigneeID, &me.ID) {
		return fail(403, "Only the assignee, the creator or a reviewer can edit this task")
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	f, err := readFields(b)
	if err != nil {
		return err
	}
	// The app sends the rule with every edit, so only a change needs a
	// reviewer (0040), and not mid-review.
	proofRule := t.RequiredProofType
	if b.has("proofRule") {
		if proofRule, err = readProofRule(b["proofRule"]); err != nil {
			return err
		}
	}
	ruleChanged := !samePtr(proofRule, t.RequiredProofType)
	if ruleChanged {
		if !lead {
			return fail(403, "Only the creator or a reviewer can change the proof rule")
		}
		if t.Status == "review" {
			return fail(409, "The proof rule cannot change while the task is in review")
		}
	}
	if !lead && f.has("assigneeId") && !eqInt(f.assigneeID, t.AssigneeID) {
		return fail(403, "Only the creator or a reviewer can reassign this task")
	}
	// The app sends the date with every edit, so only a change needs a lead (0018).
	if !lead && f.has("dueDate") && !samePtr(iso(f.dueDate), iso(t.DueDate)) {
		return fail(403, "Only the creator or a reviewer can change the due date; ask for an extension instead")
	}
	kind, tabID := t.tab()
	if err := assertAssignable(s.db, kind, tabID, f.assigneeID); err != nil {
		return err
	}
	set, values := setClause(f, false)
	if ruleChanged {
		set += ", required_proof_type = ?"
		values = append(values, proofRule)
	}
	where := " WHERE id = ?"
	values = append(values, t.ID)
	// A reassignment only applies over the assignee read above, so two at
	// once can't both notify.
	if f.has("assigneeId") {
		where += " AND assignee_id <=> ?"
		values = append(values, t.AssigneeID)
	}
	// ponytail: other fields' "before" is the read above, not the row updated; a concurrent edit can make it stale.
	logs, err := s.editLogs(t, f, me)
	if err != nil {
		return err
	}
	if ruleChanged {
		label := t.Name
		if f.has("name") {
			label = f.name
		}
		o := newObject()
		o.set("proofRule", []any{strOrNil(t.RequiredProofType), strOrNil(proofRule)})
		logs = append(logs, taskLog(me, t, label, "task.proof_rule_changed", nil, o))
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE tasks SET "+set+where, values...)
	if err != nil {
		return err
	}
	if ok, err := logIfOne(tx, res, logs...); err != nil {
		return err
	} else if !ok {
		return changedMeanwhile()
	}
	row, err := taskByID(tx, teamTaskColumns, "tasks", t.ID)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if row.AssigneeID != nil && !eqInt(row.AssigneeID, t.AssigneeID) {
		assigned(s.db, *row.AssigneeID, row, me.ID)
	}
	return c.JSON(row)
}

func (s *server) editPersonalTask(c fiber.Ctx) error {
	id, _, err := s.ownPersonalTask(c)
	if err != nil {
		return err
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	f, err := readFields(b)
	if err != nil {
		return err
	}
	if f.assigneeID != nil {
		return noAssignee()
	}
	f.drop("assigneeId")
	set, values := setClause(f, true)
	if _, err := s.db.Exec("UPDATE personal_tasks SET "+set+" WHERE id = ?", append(values, id)...); err != nil {
		return err
	}
	row, err := taskByID(s.db, personalTaskColumns, "personal_tasks", id)
	if err != nil {
		return err
	}
	return c.JSON(row)
}

// archiveTask sets cancelled_date (0019); the tab lists then leave it out.
func (s *server) archiveTask(c fiber.Ctx) error {
	me := viewer(c)
	t, err := s.teamTask(c)
	if err != nil {
		return err
	}
	if err := assertProjectOpen(s.db, t.ProjectID); err != nil {
		return err
	}
	if t.CreatorID != me.ID {
		return fail(403, "Only the creator can archive this task")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE tasks SET cancelled_date = UTC_TIMESTAMP(), updated_at = UTC_TIMESTAMP() WHERE id = ? AND cancelled_date IS NULL", t.ID)
	if err != nil {
		return err
	}
	if ok, err := logIfOne(tx, res, taskLog(me, t, t.Name, "task.archived", t.AssigneeID, nil)); err != nil {
		return err
	} else if !ok {
		return fail(409, "This task is already archived")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return c.SendStatus(204)
}
