package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
)

// Tasks, personal tasks and Task Detail, ported from tasko-cloudflare
// src/tasks.ts. This file holds what the task_*.go handlers share; the
// task types and loaders are in tasks.go.

// appStatus is the app's status name for each stored one, and dbStatus back.
var dbStatus = map[string]string{"todo": "todo", "waiting": "waiting", "inProgress": "in_progress", "review": "review", "done": "done"}

// dbStatusNames in the order tasko-cloudflare lists them in its message.
var dbStatusNames = []string{"todo", "waiting", "inProgress", "review", "done"}

// moved is the log action for a move to each status (0014); `waiting` is
// only reached by reopening.
var moved = map[string]string{"in_progress": "task.started", "done": "task.completed", "review": "task.sent_to_review", "waiting": "task.reopened"}

// teamMove is the checkbox rules (0004, 0005, 0008): what else to set for
// from → to, or false when the move is not allowed.
func teamMove(from, to string, needsReview bool) (string, bool) {
	open := from == "waiting" || from == "in_progress"
	switch {
	case from == "waiting" && to == "in_progress":
		return "start_date = COALESCE(start_date, UTC_TIMESTAMP())", true
	case open && to == "done" && !needsReview:
		return "completed_date = UTC_TIMESTAMP()", true
	case open && to == "review" && needsReview:
		return "review_date = UTC_TIMESTAMP()", true
	case from == "done" && to == "waiting":
		return "completed_date = NULL, review_date = NULL", true
	}
	return "", false
}

func personalMove(from, to string) (string, bool) {
	switch {
	case from == "todo" && to == "in_progress":
		return "", true
	case (from == "todo" || from == "in_progress") && to == "done":
		return "completed_at = UTC_TIMESTAMP()", true
	case from == "done" && to == "todo":
		return "completed_at = NULL", true
	}
	return "", false
}

func newStatus(c fiber.Ctx) (string, body, error) {
	b, err := readBody(c)
	if err != nil {
		return "", nil, err
	}
	s, _ := b.str("status")
	to, ok := dbStatus[s]
	if !ok {
		return "", nil, fail(400, "status must be one of "+strings.Join(dbStatusNames, ", "))
	}
	return to, b, nil
}

// proofLink: a proof is a link for now, an http(s) URL. Sending a task to
// review needs one (0004).
func proofLink(raw json.RawMessage) (string, error) {
	s, _ := rawString(raw)
	s = strings.TrimSpace(s)
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.ContainsAny(s, " \t\n") || len(s) > 2048 {
		return "", bad("proofUrl must be an http or https link; a task needs one to go to review")
	}
	return s, nil
}

func notAllowed(from, to string) error {
	return fail(422, fmt.Sprintf("Cannot move a task from %s to %s", from, to))
}
func changedMeanwhile() error { return fail(409, "The task changed meanwhile; reload it") }
func noAssignee() error       { return fail(422, "A personal task has no assignee") }

// dbTime is a time as the stored UTC text, `YYYY-MM-DD HH:MM:SS`.
func dbTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

// dbDate reads an ISO 8601 field into the stored UTC text.
func dbDate(raw json.RawMessage, field string) (string, error) {
	t, ok := parseDue(raw)
	if !ok {
		return "", bad(field + " must be an ISO 8601 date")
	}
	return dbTime(t), nil
}

// readProofRule: a proof rule on create (0030), image, file, link, or none.
func readProofRule(raw json.RawMessage) (*string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	s, _ := rawString(raw)
	if s != "image" && s != "file" && s != "link" {
		return nil, bad("proofRule must be image, file, link or null")
	}
	return &s, nil
}

// fields is the editable fields present in a body, in the order
// tasko-cloudflare reads them: also the order of `changes` on task.created.
type fields struct {
	present     []string
	name        string
	description *string
	priority    int64
	dueDate     *string
	assigneeID  *int64
}

func (f *fields) has(k string) bool {
	for _, p := range f.present {
		if p == k {
			return true
		}
	}
	return false
}

func (f *fields) drop(k string) {
	for i, p := range f.present {
		if p == k {
			f.present = append(f.present[:i], f.present[i+1:]...)
			return
		}
	}
}

// object is the fields as JSON, as `changes: f` writes them.
func (f *fields) object() *object {
	o := newObject()
	for _, k := range f.present {
		switch k {
		case "name":
			o.set(k, f.name)
		case "description":
			o.set(k, strOrNil(f.description))
		case "priority":
			o.set(k, int(f.priority))
		case "dueDate":
			o.set(k, strOrNil(f.dueDate))
		case "assigneeId":
			if f.assigneeID == nil {
				o.set(k, nil)
			} else {
				o.set(k, int(*f.assigneeID))
			}
		}
	}
	return o
}

func strOrNil(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// readFields reads the editable fields present; required ones must be there.
func readFields(b body, required ...string) (*fields, error) {
	for _, k := range required {
		if !b.has(k) {
			return nil, bad(k + " is required")
		}
	}
	f := &fields{}
	if b.has("name") {
		n, ok := b.str("name")
		if !ok || strings.TrimSpace(n) == "" {
			return nil, bad("name must be a non-empty string")
		}
		f.name = strings.TrimSpace(n)
		f.present = append(f.present, "name")
	}
	if b.has("description") {
		if !b.isNull("description") {
			d, ok := b.str("description")
			if !ok {
				return nil, bad("description must be a string or null")
			}
			f.description = &d
		}
		f.present = append(f.present, "description")
	}
	if b.has("priority") {
		p, ok := b.integer("priority")
		if !ok || p < 1 || p > 4 {
			return nil, bad("priority must be 1 to 4")
		}
		f.priority = p
		f.present = append(f.present, "priority")
	}
	if b.has("dueDate") {
		if !b.isNull("dueDate") {
			d, err := dbDate(b["dueDate"], "dueDate")
			if err != nil {
				return nil, err
			}
			f.dueDate = &d
		}
		f.present = append(f.present, "dueDate")
	}
	if b.has("assigneeId") {
		if !b.isNull("assigneeId") {
			a, ok := b.integer("assigneeId")
			if !ok {
				return nil, bad("assigneeId must be a user id or null")
			}
			f.assigneeID = &a
		}
		f.present = append(f.present, "assigneeId")
	}
	return f, nil
}

// isAssignable: userID is an active member of the tab, as its members list counts them.
func isAssignable(db *sql.DB, kind string, tabID, userID int64) (bool, error) {
	members := "division_members m WHERE m.division_id"
	if kind == "project" {
		members = "project_members m WHERE m.project_id"
	}
	var one int
	err := db.QueryRow("SELECT 1 FROM "+members+" = ? AND m.user_id = ? AND EXISTS (SELECT 1 FROM users u WHERE u.id = m.user_id AND u.is_active = 1)", tabID, userID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// assertAssignable: 422 unless assigneeID is nil or assignable in the tab.
func assertAssignable(db *sql.DB, kind string, tabID int64, assigneeID *int64) error {
	if assigneeID == nil {
		return nil
	}
	ok, err := isAssignable(db, kind, tabID, *assigneeID)
	if err != nil {
		return err
	}
	if !ok {
		return fail(422, "The assignee is not a member of this tab")
	}
	return nil
}

// teamTaskRow is a team task as the routes read it before changing it.
type teamTaskRow struct {
	ID                int64
	Name              string
	Description       *string
	PriorityLevel     int64
	DivisionID        int64
	ProjectID         *int64
	ParentID          *int64
	AssigneeID        *int64
	CreatorID         int64
	Status            string
	RequiredProofType *string
	DueDate           *string
	CancelledDate     *string
}

// tabOf is the tab a team task lives in: its project, or else its division.
func (t teamTaskRow) tab() (string, int64) {
	if t.ProjectID != nil {
		return "project", *t.ProjectID
	}
	return "division", t.DivisionID
}

func readTeamTask(db *sql.DB, id int64) (*teamTaskRow, error) {
	var t teamTaskRow
	err := db.QueryRow(`SELECT id, name, description, priority_level, division_id, project_id, parent_id, assignee_id, creator_id, status,
			required_proof_type, due_date, cancelled_date FROM tasks WHERE id = ?`, id).
		Scan(&t.ID, &t.Name, &t.Description, &t.PriorityLevel, &t.DivisionID, &t.ProjectID, &t.ParentID, &t.AssigneeID, &t.CreatorID, &t.Status,
			&t.RequiredProofType, &t.DueDate, &t.CancelledDate)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &t, err
}

// teamTask is the `:id` team task in one of the viewer's tabs: 404 if
// missing, 403 if outside them.
func (s *server) teamTask(c fiber.Ctx) (*teamTaskRow, error) {
	id, err := numParam(c, "id")
	if err != nil {
		return nil, err
	}
	t, err := readTeamTask(s.db, id)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, fail(404, "No such task")
	}
	kind, tabID := t.tab()
	if err := assertMember(s.db, kind, tabID, viewer(c).ID); err != nil {
		return nil, err
	}
	return t, nil
}

// liveTask is teamTask for a change: 409 once the task is archived, which
// sets cancelled_date (0019), or once its project is cancelled (0029).
// ponytail: only the task itself is checked; a sub-task of an archived task can still change.
func (s *server) liveTask(c fiber.Ctx) (*teamTaskRow, error) {
	t, err := s.teamTask(c)
	if err != nil {
		return nil, err
	}
	if t.CancelledDate != nil {
		return nil, fail(409, "This task is archived")
	}
	if err := assertProjectOpen(s.db, t.ProjectID); err != nil {
		return nil, err
	}
	return t, nil
}

// ownPersonalTask: someone else's personal task does not exist, as far as
// the viewer can tell. It answers the task's status.
func (s *server) ownPersonalTask(c fiber.Ctx) (int64, string, error) {
	id, err := numParam(c, "id")
	if err != nil {
		return 0, "", err
	}
	var status string
	err = s.db.QueryRow("SELECT status FROM personal_tasks WHERE id = ? AND user_id = ?", id, viewer(c).ID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", fail(404, "No such task")
	}
	return id, status, err
}

func taskByID(q interface {
	QueryRow(string, ...any) *sql.Row
}, columns, table string, id int64) (task, error) {
	return scanTask(q.QueryRow("SELECT "+columns+" FROM "+table+" WHERE id = ?", id))
}

// newTeamTask is what insertTeamTask writes besides the fields.
type newTeamTask struct {
	divisionID        int64
	projectID         *int64
	parentID          *int64
	creatorID         int64
	assigneeID        *int64
	requiredProofType *string
	recurringTaskID   *int64
}

// lockDivision takes the division's row for the rest of tx: two inserts
// that number codes in the same division then wait for each other. D1 runs
// one write at a time; InnoDB runs them side by side, and two INSERT ...
// SELECT MAX(code) at once deadlock on the rows they read.
func lockDivision(tx *sql.Tx, divisionID int64) error {
	var id int64
	err := tx.QueryRow("SELECT id FROM divisions WHERE id = ? FOR UPDATE", divisionID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

// insertTeamTask: the code is the division's prefix and its next number,
// worked out inside the insert, under lockDivision, so two inserts can never
// take the same one.
func insertTeamTask(tx *sql.Tx, t newTeamTask, f *fields) (int64, error) {
	if err := lockDivision(tx, t.divisionID); err != nil {
		return 0, err
	}
	priority := int64(2)
	if f.has("priority") {
		priority = f.priority
	}
	res, err := tx.Exec(`INSERT INTO tasks (code, division_id, project_id, parent_id, creator_id, assignee_id, name, description, priority_level, due_date,
			required_proof_type, recurring_task_id, created_at, updated_at)
		SELECT `+nextTaskCode("d.prefix")+`, d.id, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP()
		FROM divisions d WHERE d.id = ?`,
		t.projectID, t.parentID, t.creatorID, t.assigneeID, f.name, f.description, priority, f.dueDate, t.requiredProofType, t.recurringTaskID, t.divisionID)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *server) insertPersonalTask(userID int64, parentID *int64, f *fields) (task, error) {
	priority := int64(2)
	if f.has("priority") {
		priority = f.priority
	}
	res, err := s.db.Exec(`INSERT INTO personal_tasks (user_id, parent_id, title, note, priority_level, due_date, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())`, userID, parentID, f.name, f.description, priority, f.dueDate)
	if err != nil {
		return task{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return task{}, err
	}
	return taskByID(s.db, personalTaskColumns, "personal_tasks", id)
}

// setClause is the SET clause and its values for the fields present.
func setClause(f *fields, personal bool) (string, []any) {
	var parts []string
	var values []any
	for _, k := range f.present {
		switch k {
		case "name":
			if personal {
				parts = append(parts, "title = ?")
			} else {
				parts = append(parts, "name = ?")
			}
			values = append(values, f.name)
		case "description":
			if personal {
				parts = append(parts, "note = ?")
			} else {
				parts = append(parts, "description = ?")
			}
			values = append(values, f.description)
		case "priority":
			parts = append(parts, "priority_level = ?")
			values = append(values, f.priority)
		case "dueDate":
			parts = append(parts, "due_date = ?")
			values = append(values, f.dueDate)
		case "assigneeId":
			parts = append(parts, "assignee_id = ?")
			values = append(values, f.assigneeID)
		}
	}
	return strings.Join(append(parts, "updated_at = UTC_TIMESTAMP()"), ", "), values
}

// goneOrChanged: a guarded update matched nothing; 404 if the task was
// deleted meanwhile, else 409.
func goneOrChanged(db *sql.DB, table string, id int64) error {
	var one int
	if err := db.QueryRow("SELECT 1 FROM "+table+" WHERE id = ?", id).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		return fail(404, "No such task")
	}
	return changedMeanwhile()
}

func eqInt(a, b *int64) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }

func intOrNil(p *int64) any {
	if p == nil {
		return nil
	}
	return int(*p)
}

func taskLog(actor user, t *teamTaskRow, label, action string, target *int64, changes any) logEntry {
	return logEntry{Actor: actor, Action: action, SubjectType: "task", SubjectID: t.ID, SubjectLabel: label,
		DivisionID: t.DivisionID, ProjectID: t.ProjectID, TargetUserID: target, Changes: changes}
}

// editLogs is one log row per field f changes on t (0014). A reassignment
// logs both people: the old assignee's unassign and the new one's assign.
func (s *server) editLogs(t *teamTaskRow, f *fields, actor user) ([]logEntry, error) {
	label := t.Name
	if f.has("name") {
		label = f.name
	}
	var rows []logEntry
	change := func(key string, before, after any) *object {
		o := newObject()
		o.set(key, []any{before, after})
		return o
	}
	if f.has("name") && f.name != t.Name {
		rows = append(rows, taskLog(actor, t, label, "task.renamed", nil, change("name", t.Name, f.name)))
	}
	if f.has("description") && !samePtr(f.description, t.Description) {
		rows = append(rows, taskLog(actor, t, label, "task.description_changed", nil, change("description", strOrNil(t.Description), strOrNil(f.description))))
	}
	if f.has("priority") && f.priority != t.PriorityLevel {
		rows = append(rows, taskLog(actor, t, label, "task.priority_changed", nil, change("priority", int(t.PriorityLevel), int(f.priority))))
	}
	if f.has("dueDate") && !samePtr(f.dueDate, t.DueDate) {
		rows = append(rows, taskLog(actor, t, label, "task.due_changed", nil, change("dueDate", strOrNil(iso(t.DueDate)), strOrNil(iso(f.dueDate)))))
	}
	if f.has("assigneeId") && !eqInt(f.assigneeID, t.AssigneeID) {
		pair := []any{intOrNil(t.AssigneeID), intOrNil(f.assigneeID)}
		named := func(id int64) (*object, error) {
			name, err := userName(s.db, id)
			o := newObject()
			o.set("assigneeId", pair)
			o.set("assigneeName", name)
			return o, err
		}
		if t.AssigneeID != nil {
			o, err := named(*t.AssigneeID)
			if err != nil {
				return nil, err
			}
			rows = append(rows, taskLog(actor, t, label, "task.unassigned", t.AssigneeID, o))
		}
		if f.assigneeID != nil {
			o, err := named(*f.assigneeID)
			if err != nil {
				return nil, err
			}
			rows = append(rows, taskLog(actor, t, label, "task.assigned", f.assigneeID, o))
		}
	}
	return rows, nil
}

func assigned(db *sql.DB, to int64, t task, actor int64) {
	notify(db, []int64{to}, "task_assigned", notificationData{ActorID: actor, TaskID: &t.ID, TaskName: &t.Name})
}

// reviewersOf is the task's reviewers (0040), or with only, just that user
// if they are one: a project task's creator, the project's
// person-in-charge or its owner; a division task's creator or the
// division's admins and supervisors. Each counts only while a member
// (0002); the first decision counts, and a reviewer may review their own task.
func (s *server) reviewersOf(t *teamTaskRow, only *int64) ([]int64, error) {
	kind, tabID := t.tab()
	query := `SELECT user_id FROM project_members WHERE project_id = ? AND (role IN ('person-in-charge', 'owner') OR user_id = ?)`
	if kind == "division" {
		query = `SELECT user_id FROM division_members WHERE division_id = ? AND (role_type IN ('admin', 'supervisor') OR user_id = ?)`
	}
	args := []any{tabID, t.CreatorID}
	if only != nil {
		query += " AND user_id = ?"
		args = append(args, *only)
	}
	rows, err := s.db.Query(query+" ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *server) isReviewer(t *teamTaskRow, userID int64) (bool, error) {
	ids, err := s.reviewersOf(t, &userID)
	return len(ids) > 0, err
}

// isParentEditor: the parent's editors (0007, 0028), its creator, its
// assignee and its reviewers.
func (s *server) isParentEditor(parent *teamTaskRow, me int64) (bool, error) {
	if parent.CreatorID == me || eqInt(parent.AssigneeID, &me) {
		return true, nil
	}
	return s.isReviewer(parent, me)
}

func (s *server) assertParentEditor(parent *teamTaskRow, me int64) error {
	ok, err := s.isParentEditor(parent, me)
	if err != nil {
		return err
	}
	if !ok {
		return fail(403, "Only the task's creator, assignee or a reviewer can change its sub-tasks")
	}
	return nil
}

// assertSubtasksDone: the parent cannot go to review or done while a
// sub-task is open (0028); archived ones don't count.
func (s *server) assertSubtasksDone(table string, id int64, to string) error {
	if to != "review" && to != "done" {
		return nil
	}
	live := ""
	if table == "tasks" {
		live = " AND cancelled_date IS NULL"
	}
	var one int
	err := s.db.QueryRow("SELECT 1 FROM "+table+" WHERE parent_id = ? AND status <> 'done'"+live+" LIMIT 1", id).Scan(&one)
	if err == nil {
		return fail(409, "Finish its sub-tasks first")
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}
