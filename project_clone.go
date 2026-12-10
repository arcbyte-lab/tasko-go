package main

import (
	"database/sql"
	"slices"
	"strings"

	"github.com/gofiber/fiber/v3"
)

var copyModes = []string{"tasks", "team", "assignees"}

// cloneProject is Duplicate (0029): a division lead copies the project, and
// owns the copy. Every task that isn't archived comes along, sub-tasks under
// their parent, each `waiting` with no due date and nothing attached. `team`
// also copies the members and their roles (the old owner as a member);
// `assignees` also keeps each task's assignee who is a member. Reviewers
// aren't copied: who reviews follows the copy's roles (0040).
func (s *server) cloneProject(c fiber.Ctx) error {
	id, me, _, err := s.projectViewer(c)
	if err != nil {
		return err
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	name, ok := b.str("name")
	if !ok || strings.TrimSpace(name) == "" {
		return bad("name must be a non-empty string")
	}
	name = strings.TrimSpace(name)
	var description *string
	if !b.nullish("description") {
		d, ok := b.str("description")
		if !ok {
			return bad("description must be a string or null")
		}
		if d = strings.TrimSpace(d); d != "" {
			description = &d
		}
	}
	if !b.nullish("dueDate") {
		if _, ok := parseDue(b["dueDate"]); !ok {
			return bad("dueDate must be an ISO 8601 date")
		}
	}
	copyMode, ok := b.str("copy")
	if !ok || !slices.Contains(copyModes, copyMode) {
		return bad("copy must be one of " + strings.Join(copyModes, ", "))
	}
	source, err := projectOf(s.db, id)
	if err != nil {
		return err
	}
	if lead, err := isLead(s.db, source.DivisionID, me); err != nil {
		return err
	} else if !lead {
		return fail(403, "Only a division admin or supervisor can duplicate a project")
	}
	// Live tasks, each parent followed by its live sub-tasks.
	type liveTask struct {
		id       int64
		parentID *int64
	}
	var live []liveTask
	rows, err := s.db.Query(`SELECT t.id, t.parent_id FROM tasks t LEFT JOIN tasks p ON p.id = t.parent_id
		WHERE t.project_id = ? AND t.cancelled_date IS NULL AND (t.parent_id IS NULL OR p.cancelled_date IS NULL)
		ORDER BY COALESCE(t.parent_id, t.id), t.parent_id IS NOT NULL, t.id`, id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var t liveTask
		if err := rows.Scan(&t.id, &t.parentID); err != nil {
			rows.Close()
			return err
		}
		live = append(live, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO projects (name, description, due_date, creator_id, division_id, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 'planning', UTC_TIMESTAMP(), UTC_TIMESTAMP())`, name, description, dayOf(b, "dueDate"), me, source.DivisionID)
	if err != nil {
		return err
	}
	newID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO project_members (project_id, user_id, role, invited_by, created_at, updated_at)
		VALUES (?, ?, 'owner', NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP())`, newID, me); err != nil {
		return err
	}
	if copyMode != "tasks" {
		if _, err := tx.Exec(`INSERT INTO project_members (project_id, user_id, role, invited_by, created_at, updated_at)
			SELECT ?, user_id, CASE role WHEN 'owner' THEN 'member' ELSE role END, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP()
			FROM project_members WHERE project_id = ? AND user_id <> ?`, newID, me, id, me); err != nil {
			return err
		}
	}
	assignee := "NULL"
	if copyMode == "assignees" {
		assignee = "CASE WHEN EXISTS (SELECT 1 FROM project_members m WHERE m.project_id = ? AND m.user_id = src.assignee_id) THEN src.assignee_id END"
	}
	// The copies take the division's next codes: see lockDivision.
	if err := lockDivision(tx, source.DivisionID); err != nil {
		return err
	}
	// A sub-task's new parent is the newest top-level task in the copy.
	var lastTop int64
	for _, t := range live {
		var parent any
		if t.parentID != nil {
			parent = lastTop
		}
		args := []any{newID, parent, me}
		if copyMode == "assignees" {
			args = append(args, newID)
		}
		args = append(args, t.id)
		res, err := tx.Exec(`INSERT INTO tasks (code, division_id, project_id, parent_id, creator_id, assignee_id, name, description, priority_level,
				status, due_date, required_proof_type, created_at, updated_at)
			SELECT `+nextTaskCode("d.prefix")+`, src.division_id, ?, ?, ?, `+assignee+`, src.name, src.description, src.priority_level,
				'waiting', NULL, src.required_proof_type, UTC_TIMESTAMP(), UTC_TIMESTAMP()
			FROM tasks src JOIN divisions d ON d.id = src.division_id WHERE src.id = ?`, args...)
		if err != nil {
			return err
		}
		if t.parentID == nil {
			if lastTop, err = res.LastInsertId(); err != nil {
				return err
			}
		}
	}
	if err := logActivity(tx, logEntry{Actor: viewer(c), Action: "project.created", SubjectType: "project", SubjectID: newID, SubjectLabel: name,
		DivisionID: source.DivisionID, ProjectID: &newID, Changes: struct {
			ClonedFrom int64  `json:"clonedFrom"`
			Copy       string `json:"copy"`
		}{id, copyMode}}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if copyMode != "tasks" {
		team := column64(s.db, "SELECT user_id FROM project_members WHERE project_id = ? AND user_id <> ?", newID, me)
		if len(team) > 0 {
			memberAdded(s.db, team, newID, name, me)
		}
	}
	return c.Status(201).JSON(createdProject{"project", newID, name, "owner", source.DivisionID})
}

// column64 is one integer column, or nil on an error (logged): for who to tell.
func column64(db *sql.DB, query string, args ...any) []int64 {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var v int64
		if rows.Scan(&v) == nil {
			out = append(out, v)
		}
	}
	return out
}
