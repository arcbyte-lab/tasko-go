package main

import (
	"database/sql"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// The tabs (0002): private, the viewer's divisions, then their projects.
// Ported from tasko-cloudflare src/tabs.ts.

// taskStatus is the app's name for each stored status.
var taskStatus = map[string]string{"todo": "todo", "waiting": "waiting", "in_progress": "inProgress", "review": "review", "done": "done"}

// iso turns the stored UTC text, `YYYY-MM-DD HH:MM:SS`, into ISO 8601. A bare
// date is midnight UTC.
func iso(d *string) *string {
	if d == nil || *d == "" {
		return nil
	}
	s := strings.Replace(*d, " ", "T", 1)
	switch {
	case !strings.Contains(s, "T"):
		s += "T00:00:00Z"
	case !strings.HasSuffix(s, "Z") && !hasOffset(s):
		s += "Z"
	}
	return &s
}

// hasOffset: the string ends in ±HH:MM.
func hasOffset(s string) bool {
	if len(s) < 6 {
		return false
	}
	t := s[len(s)-6:]
	return (t[0] == '+' || t[0] == '-') && isDigits(t[1:3]) && t[3] == ':' && isDigits(t[4:])
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// task is the one Task shape both tables answer with, named as in the
// app's models.dart.
type task struct {
	ID                int64   `json:"id"`
	Name              string  `json:"name"`
	Status            string  `json:"status"`
	Priority          int64   `json:"priority"`
	DueDate           *string `json:"dueDate"`
	Description       *string `json:"description"`
	AssigneeID        *int64  `json:"assigneeId"`
	CreatorID         int64   `json:"creatorId"`
	RequiredProofType *string `json:"requiredProofType"`
	Personal          bool    `json:"personal"`
	Code              *string `json:"code"`
	ParentID          *int64  `json:"parentId"`
	CompletedAt       *string `json:"completedAt"`
	RecurringTaskID   *int64  `json:"recurringTaskId"`
}

const teamTaskColumns = `id, name, status, priority_level, due_date, description, assignee_id, creator_id, required_proof_type,
	0 personal, code, parent_id, completed_date completed_at, recurring_task_id`

const personalTaskColumns = `id, title name, status, priority_level, due_date, note description, null assignee_id, user_id creator_id,
	null required_proof_type, 1 personal, null code, parent_id, completed_at, null recurring_task_id`

type scanner interface{ Scan(dest ...any) error }

// scanTask reads one row of teamTaskColumns or personalTaskColumns.
func scanTask(row scanner) (task, error) {
	var t task
	var status string
	var personal int
	err := row.Scan(&t.ID, &t.Name, &status, &t.Priority, &t.DueDate, &t.Description, &t.AssigneeID, &t.CreatorID,
		&t.RequiredProofType, &personal, &t.Code, &t.ParentID, &t.CompletedAt, &t.RecurringTaskID)
	t.Status = taskStatus[status]
	t.Personal = personal == 1
	t.DueDate = iso(t.DueDate)
	t.CompletedAt = iso(t.CompletedAt)
	return t, err
}

func queryTasks(db *sql.DB, query string, args ...any) ([]task, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

// The tabs the viewer (the first ?) sees. GET /tabs and assertMember share
// them, so a hidden tab can't be opened by id. Membership is the member
// tables alone (0002).
const visibleDivision = `d.deleted_at IS NULL
	AND EXISTS (SELECT 1 FROM division_members m WHERE m.division_id = d.id AND m.user_id = ?)`

const visibleProject = `p.status <> 'archived'
	AND EXISTS (SELECT 1 FROM divisions d WHERE d.id = p.division_id AND d.deleted_at IS NULL)
	AND EXISTS (SELECT 1 FROM project_members m WHERE m.project_id = p.id AND m.user_id = ?)`

// tabParams reads a tab route's :kind and :id as Hono's
// `:kind{private|division|project}/:id{[0-9]+}` does: anything else is no
// route. An id too big for int64 is one no tab has.
func tabParams(c fiber.Ctx) (string, int64, error) {
	kind, raw := c.Params("kind"), c.Params("id")
	if (kind != "private" && kind != "division" && kind != "project") || !isDigits(raw) {
		return "", 0, errNoRoute
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		id = -1
	}
	return kind, id, nil
}

// assertMember is a 403 unless the viewer can see the division or project;
// the private tab is only id 0.
func assertMember(db *sql.DB, kind string, id, userID int64) error {
	if kind == "private" {
		if id != 0 {
			return fail(404, "The private tab is 0")
		}
		return nil
	}
	query := "SELECT 1 FROM divisions d WHERE d.id = ? AND " + visibleDivision
	if kind == "project" {
		query = "SELECT 1 FROM projects p WHERE p.id = ? AND " + visibleProject
	}
	var one int
	err := db.QueryRow(query, id, userID).Scan(&one)
	if err == sql.ErrNoRows {
		return fail(403, "Not a member")
	}
	return err
}

type tab struct {
	Kind       string  `json:"kind"`
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	Role       *string `json:"role"`
	DivisionID *int64  `json:"divisionId"`
}

// getTabs: a cancelled project leaves the list, so it leaves home, the
// calendar, the counts and My Tasks (0029; v2-A7). visibleProject keeps it
// everywhere else. `role` is the viewer's, so the app knows which buttons to
// show; the server still checks every change. A project's `divisionId` tells
// it whose leads may duplicate it (0029); null on the others.
func (s *server) getTabs(c fiber.Ctx) error {
	me := viewer(c).ID
	rows, err := s.db.Query(`SELECT 'division' kind, d.id, d.name,
			(SELECT m.role_type FROM division_members m WHERE m.division_id = d.id AND m.user_id = ?) role,
			NULL division_id
		FROM divisions d WHERE `+visibleDivision+`
		UNION ALL
		SELECT 'project', p.id, p.name,
			(SELECT m.role FROM project_members m WHERE m.project_id = p.id AND m.user_id = ?),
			p.division_id
		FROM projects p WHERE `+visibleProject+` AND p.status <> 'cancelled'
		ORDER BY kind, id`, me, me, me, me)
	if err != nil {
		return err
	}
	defer rows.Close()
	list := []tab{{Kind: "private", ID: 0, Name: "private"}}
	for rows.Next() {
		var t tab
		if err := rows.Scan(&t.Kind, &t.ID, &t.Name, &t.Role, &t.DivisionID); err != nil {
			return err
		}
		list = append(list, t)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return c.JSON(list)
}

func (s *server) getTabTasks(c fiber.Ctx) error {
	kind, id, err := tabParams(c)
	if err != nil {
		return err
	}
	me := viewer(c).ID
	if err := assertMember(s.db, kind, id, me); err != nil {
		return err
	}
	var list []task
	switch kind {
	case "private":
		list, err = queryTasks(s.db, "SELECT "+personalTaskColumns+" FROM personal_tasks WHERE user_id = ? AND parent_id IS NULL ORDER BY position, id", me)
	case "division":
		list, err = queryTasks(s.db, "SELECT "+teamTaskColumns+" FROM tasks WHERE division_id = ? AND project_id IS NULL AND parent_id IS NULL AND cancelled_date IS NULL ORDER BY id", id)
	default:
		list, err = queryTasks(s.db, "SELECT "+teamTaskColumns+" FROM tasks WHERE project_id = ? AND parent_id IS NULL AND cancelled_date IS NULL ORDER BY id", id)
	}
	if err != nil {
		return err
	}
	return c.JSON(list)
}

type idName struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type member struct {
	User     person  `json:"user"`
	Role     string  `json:"role"`
	Division *string `json:"division"`
}

// memberDivision is a member's own division, shown under their name in the
// team sheet (v2-B18); one per user (0039).
const memberDivision = `(SELECT d.name FROM division_members dm JOIN divisions d ON d.id = dm.division_id
	WHERE dm.user_id = u.id AND d.deleted_at IS NULL ORDER BY dm.id LIMIT 1) division`

// membersOf: who a task in the tab can be assigned to, its active members,
// the viewer first.
func membersOf(db *sql.DB, kind string, id, viewerID int64) ([]member, error) {
	query := `SELECT u.id, u.name, u.avatar, m.role_type role, ` + memberDivision + ` FROM division_members m JOIN users u ON u.id = m.user_id WHERE m.division_id = ? AND u.is_active = 1`
	if kind == "project" {
		query = `SELECT u.id, u.name, u.avatar, m.role, ` + memberDivision + ` FROM project_members m JOIN users u ON u.id = m.user_id WHERE m.project_id = ? AND u.is_active = 1`
	}
	rows, err := db.Query(query+" ORDER BY u.id <> ?, u.id", id, viewerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []member{}
	for rows.Next() {
		var m member
		if err := rows.Scan(&m.User.ID, &m.User.Name, &m.User.Avatar, &m.Role, &m.Division); err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

func (s *server) getTabMembers(c fiber.Ctx) error {
	kind, id, err := tabParams(c)
	if err != nil {
		return err
	}
	me := viewer(c).ID
	if err := assertMember(s.db, kind, id, me); err != nil {
		return err
	}
	if kind == "private" {
		return c.JSON([]member{})
	}
	list, err := membersOf(s.db, kind, id, me)
	if err != nil {
		return err
	}
	for i := range list {
		s.sign(c, &list[i].User)
	}
	return c.JSON(list)
}
