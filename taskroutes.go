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
// src/tasks.ts. The shared pieces are in tasks.go.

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

func (s *server) moveTask(c fiber.Ctx) error {
	to, b, err := newStatus(c)
	if err != nil {
		return err
	}
	// Only in a tab the viewer can see; then the assignee ticks it, or anyone
	// if it's unassigned.
	t, err := s.liveTask(c)
	if err != nil {
		return err
	}
	return s.move(c, t, to, func() (*newProof, error) {
		// An Image or File task takes an upload, POST /tasks/:id/proof (v2-A18).
		if rule := t.RequiredProofType; rule != nil && *rule != "link" {
			return nil, fail(422, "This task needs an uploaded "+*rule+" as its proof, not a link")
		}
		p, err := proofLink(b["proofUrl"])
		if err != nil {
			return nil, err
		}
		return &newProof{kind: "link", file: p}, nil
	})
}

// newProof is the proof a move to review writes: a link, or an uploaded
// file's key under MEDIA_DIR with its name and size.
type newProof struct {
	kind, file string
	name       *string
	size       *int64
}

// move is a team task's status change, shared by the status route and the
// proof upload. proof is asked for only on a move to review, after the
// assignee and the move are checked.
func (s *server) move(c fiber.Ctx, t *teamTaskRow, to string, proofFor func() (*newProof, error)) error {
	me := viewer(c)
	if t.AssigneeID != nil && *t.AssigneeID != me.ID {
		// A sub-task's parent's editors may tick it too (0028).
		ok := false
		if t.ParentID != nil {
			parent, err := readTeamTask(s.db, *t.ParentID)
			if err != nil {
				return err
			}
			if parent != nil {
				if ok, err = s.isParentEditor(parent, me.ID); err != nil {
					return err
				}
			}
		}
		if !ok {
			return fail(403, "Only the assignee can change this task")
		}
	}
	also, ok := teamMove(t.Status, to, t.RequiredProofType != nil)
	if !ok {
		return notAllowed(t.Status, to)
	}
	var proof *newProof
	if to == "review" {
		p, err := proofFor()
		if err != nil {
			return err
		}
		proof = p
	}
	if err := s.assertSubtasksDone("tasks", t.ID, to); err != nil {
		return err
	}
	changes := newObject()
	changes.set("status", []any{t.Status, to})
	if proof != nil && proof.kind == "link" {
		changes.set("proofUrl", proof.file)
	} else if proof != nil {
		changes.set("proofFile", *proof.name)
	}
	if also != "" {
		also += ", "
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE tasks SET status = ?, "+also+"updated_at = UTC_TIMESTAMP() WHERE id = ? AND status = ?", to, t.ID, t.Status)
	if err != nil {
		return err
	}
	// With a proof, one transaction: the proof row is written only if the
	// status moved, and the log row only if both were.
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return goneOrChanged(s.db, "tasks", t.ID)
	}
	if proof != nil {
		if _, err := tx.Exec(`INSERT INTO proofs (task_id, user_id, file, kind, original_name, size, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())`, t.ID, me.ID, proof.file, proof.kind, proof.name, proof.size); err != nil {
			return err
		}
	}
	if err := logActivity(tx, taskLog(me, t, t.Name, moved[to], t.AssigneeID, changes)); err != nil {
		return err
	}
	row, err := taskByID(tx, teamTaskColumns, "tasks", t.ID)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if to == "review" {
		reviewers, err := s.reviewersOf(t, nil)
		if err == nil {
			notify(s.db, reviewers, "task_review_requested", notificationData{ActorID: me.ID, TaskID: &row.ID, TaskName: &row.Name})
		}
	}
	return c.JSON(row)
}

func (s *server) movePersonalTask(c fiber.Ctx) error {
	to, _, err := newStatus(c)
	if err != nil {
		return err
	}
	id, from, err := s.ownPersonalTask(c)
	if err != nil {
		return err
	}
	also, ok := personalMove(from, to)
	if !ok {
		return notAllowed(from, to)
	}
	if err := s.assertSubtasksDone("personal_tasks", id, to); err != nil {
		return err
	}
	if also != "" {
		also += ", "
	}
	res, err := s.db.Exec("UPDATE personal_tasks SET status = ?, "+also+"updated_at = UTC_TIMESTAMP() WHERE id = ? AND status = ?", to, id, from)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return goneOrChanged(s.db, "personal_tasks", id)
	}
	row, err := taskByID(s.db, personalTaskColumns, "personal_tasks", id)
	if err != nil {
		return err
	}
	return c.JSON(row)
}

// getTask is one team task, for opening it from an activity log row (0014).
func (s *server) getTask(c fiber.Ctx) error {
	t, err := s.teamTask(c)
	if err != nil {
		return err
	}
	row, err := taskByID(s.db, teamTaskColumns, "tasks", t.ID)
	if err != nil {
		return err
	}
	return c.JSON(row)
}

type rule struct {
	Frequency string  `json:"frequency"`
	Every     int64   `json:"every"`
	Weekdays  []int64 `json:"weekdays"`
	DueTime   *string `json:"dueTime"`
	EndsOn    *string `json:"endsOn"`
	EndsAfter *int64  `json:"endsAfter"`
}

// ruleOf is a schedule's rule (0024), from its columns.
func ruleOf(frequency string, scheduleDays, dueTime, endsOn *string, endsAfter *int64) rule {
	r := rule{Frequency: frequency, Every: 1, Weekdays: []int64{}, DueTime: dueTime, EndsOn: endsOn, EndsAfter: endsAfter}
	if scheduleDays != nil && *scheduleDays != "" {
		var days struct {
			Every    *int64  `json:"every"`
			Weekdays []int64 `json:"weekdays"`
		}
		if json.Unmarshal([]byte(*scheduleDays), &days) == nil {
			if days.Every != nil {
				r.Every = *days.Every
			}
			if days.Weekdays != nil {
				r.Weekdays = days.Weekdays
			}
		}
	}
	return r
}

type reviewOut struct {
	State string  `json:"state"`
	Note  *string `json:"note"`
	By    *idName `json:"by"`
	At    *string `json:"at"`
}

type proofOut struct {
	URL       string    `json:"url"`
	Kind      string    `json:"kind"`
	FileName  *string   `json:"fileName"`
	Size      *int64    `json:"size"`
	Author    idName    `json:"author"`
	CreatedAt *string   `json:"createdAt"`
	Review    reviewOut `json:"review"`
}

type commentOut struct {
	Author    person  `json:"author"`
	Body      string  `json:"body"`
	CreatedAt *string `json:"createdAt"`
}

type tabRef struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type scheduleRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Rule rule   `json:"rule"`
}

type detailOut struct {
	Tab                 tabRef       `json:"tab"`
	ReadOnly            bool         `json:"readOnly"`
	Subtasks            []task       `json:"subtasks"`
	Comments            []commentOut `json:"comments"`
	Assignee            *person      `json:"assignee"`
	Proof               *proofOut    `json:"proof"`
	Proofs              []proofOut   `json:"proofs"`
	Reviewers           []idName     `json:"reviewers"`
	PendingExtension    *string      `json:"pendingExtension"`
	CanReview           bool         `json:"canReview"`
	CanArchive          bool         `json:"canArchive"`
	CanRequestExtension bool         `json:"canRequestExtension"`
	CanViewLog          bool         `json:"canViewLog"`
	Recurring           *scheduleRef `json:"recurring"`
}

func (s *server) taskDetail(c fiber.Ctx) error {
	me := viewer(c).ID
	t, err := s.teamTask(c)
	if err != nil {
		return err
	}
	kind, tabID := t.tab()
	d := detailOut{Tab: tabRef{Kind: kind, ID: tabID}, Comments: []commentOut{}, Proofs: []proofOut{}, Reviewers: []idName{}}
	if kind == "project" {
		var status string
		if err := s.db.QueryRow("SELECT name, status FROM projects WHERE id = ?", tabID).Scan(&d.Tab.Name, &status); err != nil {
			return err
		}
		// Its project is cancelled (0029): it can be read, not changed.
		d.ReadOnly = status == "cancelled"
	} else if err := s.db.QueryRow("SELECT name FROM divisions WHERE id = ?", tabID).Scan(&d.Tab.Name); err != nil {
		return err
	}
	if d.Subtasks, err = queryTasks(s.db, "SELECT "+teamTaskColumns+" FROM tasks WHERE parent_id = ? AND cancelled_date IS NULL ORDER BY created_at, id", t.ID); err != nil {
		return err
	}
	rows, err := s.db.Query(`SELECT u.id, u.name, u.avatar, COALESCE(c.comment, ''), c.created_at FROM comments c JOIN users u ON u.id = c.user_id
		WHERE c.task_id = ? AND c.deleted_at IS NULL ORDER BY c.created_at, c.id`, t.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var m commentOut
		if err := rows.Scan(&m.Author.ID, &m.Author.Name, &m.Author.Avatar, &m.Body, &m.CreatedAt); err != nil {
			rows.Close()
			return err
		}
		s.sign(c, &m.Author)
		m.CreatedAt = iso(m.CreatedAt)
		d.Comments = append(d.Comments, m)
	}
	rows.Close()
	if t.AssigneeID != nil {
		var a person
		if err := s.db.QueryRow("SELECT id, name, avatar FROM users WHERE id = ?", *t.AssigneeID).Scan(&a.ID, &a.Name, &a.Avatar); err == nil {
			s.sign(c, &a)
			d.Assignee = &a
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	// Only the review and extension flags read it, so skip the query when neither can be true.
	reviewer := false
	if t.Status == "review" || eqInt(t.AssigneeID, &me) {
		if reviewer, err = s.isReviewer(t, me); err != nil {
			return err
		}
	}
	type stored struct {
		proofOut
		created string
	}
	var proofs []stored
	rows, err = s.db.Query(`SELECT p.id, p.file, p.kind, p.original_name, p.size, u.id, u.name, p.created_at FROM proofs p JOIN users u ON u.id = p.user_id
		WHERE p.task_id = ? ORDER BY p.created_at DESC, p.id DESC`, t.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var p stored
		var proofID int64
		if err := rows.Scan(&proofID, &p.URL, &p.Kind, &p.FileName, &p.Size, &p.Author.ID, &p.Author.Name, &p.created); err != nil {
			rows.Close()
			return err
		}
		// A file under MEDIA_DIR goes out as a signed link, as Media sends it (v2-A18).
		if !isLink(p.URL) {
			p.URL = signedURL(s.cfg.mediaURLKey, c.BaseURL(), fmt.Sprintf("proof-%d", proofID), time.Now())
		}
		p.CreatedAt = iso(&p.created)
		proofs = append(proofs, p)
	}
	rows.Close()
	var pending *string
	if err := s.db.QueryRow("SELECT requested_due_date FROM task_deadline_requests WHERE task_id = ? AND status = 'pending' LIMIT 1", t.ID).Scan(&pending); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if d.CanViewLog, err = opensLog(s.db, kind, tabID, me); err != nil {
		return err
	}
	type review struct {
		decision string
		reason   *string
		created  string
		by       idName
	}
	var reviews []review
	rows, err = s.db.Query(`SELECT r.decision, r.reason, r.created_at, u.id, u.name FROM task_reviews r JOIN users u ON u.id = r.reviewer_id
		WHERE r.task_id = ? ORDER BY r.created_at, r.id`, t.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var r review
		if err := rows.Scan(&r.decision, &r.reason, &r.created, &r.by.ID, &r.by.Name); err != nil {
			rows.Close()
			return err
		}
		reviews = append(reviews, r)
	}
	rows.Close()
	reviewers, err := s.reviewersOf(t, nil)
	if err != nil {
		return err
	}
	if len(reviewers) > 0 {
		args := make([]any, len(reviewers))
		for i, id := range reviewers {
			args[i] = id
		}
		rows, err = s.db.Query("SELECT id, name FROM users WHERE id IN (?"+strings.Repeat(", ?", len(reviewers)-1)+") ORDER BY name COLLATE utf8mb4_bin", args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var u idName
			if err := rows.Scan(&u.ID, &u.Name); err != nil {
				rows.Close()
				return err
			}
			d.Reviewers = append(d.Reviewers, u)
		}
		rows.Close()
	}
	var schedule struct {
		id                            int64
		name, frequency               string
		scheduleDays, dueTime, endsOn *string
		endsAfter                     *int64
	}
	err = s.db.QueryRow(`SELECT r.id, r.name, r.frequency, r.schedule_days, r.due_time, r.ends_on, r.ends_after
		FROM recurring_tasks r JOIN tasks t ON t.recurring_task_id = r.id WHERE t.id = ?`, t.ID).
		Scan(&schedule.id, &schedule.name, &schedule.frequency, &schedule.scheduleDays, &schedule.dueTime, &schedule.endsOn, &schedule.endsAfter)
	if err == nil {
		// An occurrence names its schedule and rule, for the context strip (F8, 0024).
		d.Recurring = &scheduleRef{schedule.id, schedule.name, ruleOf(schedule.frequency, schedule.scheduleDays, schedule.dueTime, schedule.endsOn, schedule.endsAfter)}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// A submission's review is the first decision after it and before the
	// next one; none yet is pending.
	for i, p := range proofs {
		p.Review = reviewOut{State: "pending"}
		for _, r := range reviews {
			if r.created >= p.created && (i == 0 || r.created < proofs[i-1].created) {
				state := "declined"
				if r.decision == "approved" {
					state = "approved"
				}
				by := r.by
				p.Review = reviewOut{State: state, Note: r.reason, By: &by, At: iso(&r.created)}
				break
			}
		}
		d.Proofs = append(d.Proofs, p.proofOut)
	}
	// Every proof, newest first: an earlier one stays after a rejection. `proof` is the newest.
	if len(d.Proofs) > 0 {
		d.Proof = &d.Proofs[0]
	}
	// The date an assignee asked for and nobody has decided on yet, or null.
	d.PendingExtension = iso(pending)
	d.CanReview = t.Status == "review" && reviewer
	d.CanArchive = t.CreatorID == me
	// Only open tasks can be overdue (0004).
	d.CanRequestExtension = eqInt(t.AssigneeID, &me) && !reviewer && (t.Status == "waiting" || t.Status == "in_progress")
	return c.JSON(d)
}

func (s *server) personalTaskDetail(c fiber.Ctx) error {
	id, _, err := s.ownPersonalTask(c)
	if err != nil {
		return err
	}
	subtasks, err := queryTasks(s.db, "SELECT "+personalTaskColumns+" FROM personal_tasks WHERE parent_id = ? ORDER BY created_at, id", id)
	if err != nil {
		return err
	}
	return c.JSON(struct {
		Tab                 tabRef       `json:"tab"`
		Subtasks            []task       `json:"subtasks"`
		Comments            []commentOut `json:"comments"`
		Assignee            *person      `json:"assignee"`
		Proof               *proofOut    `json:"proof"`
		Proofs              []proofOut   `json:"proofs"`
		CanReview           bool         `json:"canReview"`
		CanArchive          bool         `json:"canArchive"`
		CanRequestExtension bool         `json:"canRequestExtension"`
	}{Tab: tabRef{"private", 0, "private"}, Subtasks: subtasks, Comments: []commentOut{}, Proofs: []proofOut{}})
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
