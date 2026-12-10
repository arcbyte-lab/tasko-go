package main

import (
	"database/sql"
	"errors"

	"github.com/gofiber/fiber/v3"
)

type memberOut struct {
	User idName `json:"user"`
	Role string `json:"role"`
}

// addMember: an owner or person-in-charge adds someone directly; there is
// no invitation step (0010).
func (s *server) addMember(c fiber.Ctx) error {
	id, me, myRole, err := s.projectViewer(c)
	if err != nil {
		return err
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	userID, ok := b.integer("userId")
	if !ok {
		return bad("userId must be a user id")
	}
	role := "member"
	if b.has("role") {
		if role, err = readRole(b["role"]); err != nil {
			return err
		}
	}
	if !manages(myRole) {
		return fail(403, "Only an owner or person-in-charge can add members")
	}
	if err := assertProjectOpen(s.db, &id); err != nil {
		return err
	}
	if role == "owner" {
		if *myRole == "owner" {
			return ownerByHandover()
		}
		return ownersOnly()
	}
	var u idName
	var active int
	err = s.db.QueryRow("SELECT id, name, is_active FROM users WHERE id = ?", userID).Scan(&u.ID, &u.Name, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return fail(404, "No such user")
	}
	if err != nil {
		return err
	}
	if active == 0 {
		return fail(422, "That user is not active")
	}
	p, err := projectOf(s.db, id)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT IGNORE INTO project_members (project_id, user_id, role, invited_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())`, id, u.ID, role, me)
	if err != nil {
		return err
	}
	wrote, err := logIfOne(tx, res, memberLog(viewer(c), p, "member.added", u, struct {
		Role string `json:"role"`
	}{role}))
	if err != nil {
		return err
	}
	if !wrote {
		return fail(409, "Already a member")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	memberAdded(s.db, []int64{u.ID}, id, p.Name, me)
	return c.Status(201).JSON(memberOut{u, role})
}

// userName is a user's name, "" if there's none.
func userName(db *sql.DB, id int64) (string, error) {
	var name string
	err := db.QueryRow("SELECT name FROM users WHERE id = ?", id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

func (s *server) setMemberRole(c fiber.Ctx) error {
	id, _, myRole, err := s.projectViewer(c)
	if err != nil {
		return err
	}
	userID, err := numParam(c, "userId")
	if err != nil {
		return err
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	role, err := readRole(b["role"])
	if err != nil {
		return err
	}
	if !manages(myRole) {
		return fail(403, "Only an owner or person-in-charge can change roles")
	}
	if err := assertProjectOpen(s.db, &id); err != nil {
		return err
	}
	current, err := roleIn(s.db, id, userID)
	if err != nil {
		return err
	}
	if current == nil {
		return notMember()
	}
	if (role == "owner" || *current == "owner") && *myRole != "owner" {
		return ownersOnly()
	}
	if *current == "owner" {
		return handOverFirst()
	}
	name, err := userName(s.db, userID)
	if err != nil {
		return err
	}
	p, err := projectOf(s.db, id)
	if err != nil {
		return err
	}
	me := viewer(c)
	target := idName{userID, name}
	type roleChange struct {
		Role []string `json:"role"`
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if role == "owner" {
		// A handover (0023): the old owner steps down first, so the one-owner
		// index holds; the new one goes up only if that happened, so two
		// handovers at once can't both win.
		down, err := tx.Exec("UPDATE project_members SET role = 'member', updated_at = UTC_TIMESTAMP() WHERE project_id = ? AND user_id = ? AND role = 'owner'", id, me.ID)
		if err != nil {
			return err
		}
		if n, err := down.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return fail(409, "The project was handed over meanwhile")
		}
		if _, err := tx.Exec("UPDATE project_members SET role = 'owner', updated_at = UTC_TIMESTAMP() WHERE project_id = ? AND user_id = ?", id, userID); err != nil {
			return err
		}
		if err := logActivity(tx, memberLog(me, p, "member.role_changed", target, roleChange{[]string{*current, "owner"}})); err != nil {
			return err
		}
		if err := logActivity(tx, memberLog(me, p, "member.role_changed", idName{me.ID, me.Name}, roleChange{[]string{"owner", "member"}})); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec("UPDATE project_members SET role = ?, updated_at = UTC_TIMESTAMP() WHERE project_id = ? AND user_id = ?", role, id, userID); err != nil {
			return err
		}
		if role != *current {
			if err := logActivity(tx, memberLog(me, p, "member.role_changed", target, roleChange{[]string{*current, role}})); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return c.JSON(memberOut{target, role})
}

// removeMember: a manager removes someone, or anyone removes themselves
// (leaving). Their not-yet-started or in-progress tasks in the project lose
// their assignee; tasks in review keep it (0010).
func (s *server) removeMember(c fiber.Ctx) error {
	id, me, myRole, err := s.projectViewer(c)
	if err != nil {
		return err
	}
	userID, err := numParam(c, "userId")
	if err != nil {
		return err
	}
	self := userID == me
	if !self && !manages(myRole) {
		return fail(403, "Only an owner or person-in-charge can remove members")
	}
	if err := assertProjectOpen(s.db, &id); err != nil {
		return err
	}
	current := myRole
	if !self {
		if current, err = roleIn(s.db, id, userID); err != nil {
			return err
		}
	}
	if current == nil {
		return notMember()
	}
	if !self && *current == "owner" && *myRole != "owner" {
		return ownersOnly()
	}
	if *current == "owner" {
		return handOverFirst()
	}
	name, err := userName(s.db, userID)
	if err != nil {
		return err
	}
	p, err := projectOf(s.db, id)
	if err != nil {
		return err
	}
	// ponytail: read before the transaction, so a task assigned to them
	// meanwhile is unassigned but not logged.
	type openTask struct {
		id   int64
		name string
	}
	var open []openTask
	rows, err := s.db.Query(`SELECT id, name FROM tasks WHERE project_id = ? AND assignee_id = ? AND status IN ('todo', 'waiting', 'in_progress') ORDER BY id`, id, userID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var t openTask
		if err := rows.Scan(&t.id, &t.name); err != nil {
			rows.Close()
			return err
		}
		open = append(open, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	ids := make([]int64, len(open))
	for i, t := range open {
		ids[i] = t.id
	}
	action := "member.removed"
	if self {
		action = "member.left"
	}
	actor := viewer(c)
	entries := []logEntry{memberLog(actor, p, action, idName{userID, name}, struct {
		Role              string  `json:"role"`
		UnassignedTaskIDs []int64 `json:"unassignedTaskIds"`
	}{*current, ids})}
	for _, t := range open {
		entries = append(entries, logEntry{Actor: actor, Action: "task.unassigned", SubjectType: "task", SubjectID: t.id, SubjectLabel: t.name,
			DivisionID: p.DivisionID, ProjectID: &id, TargetUserID: &userID, Changes: struct {
				AssigneeID   []*int64 `json:"assigneeId"`
				AssigneeName string   `json:"assigneeName"`
			}{[]*int64{&userID, nil}, name}})
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("DELETE FROM project_members WHERE project_id = ? AND user_id = ?", id, userID)
	if err != nil {
		return err
	}
	removed, err := logIfOne(tx, res, entries...)
	if err != nil {
		return err
	}
	if !removed {
		return notMember()
	}
	if _, err := tx.Exec(`UPDATE tasks SET assignee_id = NULL, updated_at = UTC_TIMESTAMP()
		WHERE project_id = ? AND assignee_id = ? AND status IN ('todo', 'waiting', 'in_progress')`, id, userID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return c.SendStatus(204)
}
