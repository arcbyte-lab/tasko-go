package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// Projects and their members (0010, 0023, 0029), ported from
// tasko-cloudflare src/projects.ts.

var projectRoles = []string{"owner", "person-in-charge", "member", "viewer"}

func manages(role *string) bool {
	return role != nil && (*role == "owner" || *role == "person-in-charge")
}

func roleIn(db *sql.DB, projectID, userID int64) (*string, error) {
	var role string
	err := db.QueryRow("SELECT role FROM project_members WHERE project_id = ? AND user_id = ?", projectID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &role, nil
}

func ownersOnly() error { return fail(403, "Only an owner can make or remove an owner") }

// handOverFirst: the owner's own row is locked, no role change and no
// leaving, until they hand over (0023).
func handOverFirst() error { return fail(422, "The owner hands the project over first") }
func ownerByHandover() error {
	return fail(422, "A project has one owner: make someone owner by handing it over")
}
func notMember() error { return fail(404, "Not a member of this project") }

func readRole(raw json.RawMessage) (string, error) {
	role, ok := rawString(raw)
	if !ok || !slices.Contains(projectRoles, role) {
		return "", bad("role must be one of " + strings.Join(projectRoles, ", "))
	}
	return role, nil
}

// projectViewer is the project id and the viewer's role in it; a 403 unless
// they can see the project.
func (s *server) projectViewer(c fiber.Ctx) (id, me int64, myRole *string, err error) {
	if id, err = numParam(c, "id"); err != nil {
		return
	}
	me = viewer(c).ID
	if err = assertMember(s.db, "project", id, me); err != nil {
		return
	}
	myRole, err = roleIn(s.db, id, me)
	return
}

type projectRef struct {
	ID         int64
	Name       string
	DivisionID int64
}

func projectOf(db *sql.DB, id int64) (projectRef, error) {
	p := projectRef{ID: id}
	err := db.QueryRow("SELECT name, division_id FROM projects WHERE id = ?", id).Scan(&p.Name, &p.DivisionID)
	return p, err
}

// memberLog is a `member.*` log row for u in p (0014).
func memberLog(actor user, p projectRef, action string, u idName, changes any) logEntry {
	return logEntry{Actor: actor, Action: action, SubjectType: "member", SubjectID: u.ID, SubjectLabel: u.Name,
		DivisionID: p.DivisionID, ProjectID: &p.ID, TargetUserID: &u.ID, Changes: changes}
}

// isLead: an admin or supervisor of a division that isn't deleted (0010).
func isLead(db *sql.DB, divisionID, me int64) (bool, error) {
	var role string
	err := db.QueryRow(`SELECT m.role_type FROM division_members m JOIN divisions d ON d.id = m.division_id
		WHERE m.division_id = ? AND m.user_id = ? AND d.deleted_at IS NULL`, divisionID, me).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return role == "admin" || role == "supervisor", err
}

type newMember struct {
	userID int64
	role   string
}

// readMembers reads a new project's `members`, [{userId, role}]: never the
// owner role or the creator (0023).
func readMembers(raw json.RawMessage, me int64) ([]newMember, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var list []json.RawMessage
	if raw[0] != '[' || json.Unmarshal(raw, &list) != nil {
		return nil, bad("members must be a list of {userId, role}")
	}
	seen := map[int64]bool{}
	var out []newMember
	for _, item := range list {
		var m body
		if len(item) == 0 || item[0] != '{' || json.Unmarshal(item, &m) != nil {
			m = body{}
		}
		userID, ok := m.integer("userId")
		if !ok {
			return nil, bad("each member needs a userId")
		}
		if userID == me {
			return nil, bad("the creator is already the owner")
		}
		if seen[userID] {
			return nil, bad("a member is listed twice")
		}
		seen[userID] = true
		role := "member"
		if m.has("role") {
			var err error
			if role, err = readRole(m["role"]); err != nil {
				return nil, err
			}
		}
		if role == "owner" {
			return nil, ownerByHandover()
		}
		out = append(out, newMember{userID, role})
	}
	return out, nil
}

// activeUsers is the names of ids, all of which must be active users: 404
// for an unknown one, 422 for an inactive one.
func activeUsers(db *sql.DB, ids []int64) (map[int64]string, error) {
	names := map[int64]string{}
	if len(ids) == 0 {
		return names, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := db.Query("SELECT id, name, is_active FROM users WHERE id IN (?"+strings.Repeat(", ?", len(ids)-1)+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	inactive := false
	for rows.Next() {
		var id int64
		var name string
		var active int
		if err := rows.Scan(&id, &name, &active); err != nil {
			return nil, err
		}
		names[id] = name
		inactive = inactive || active == 0
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(names) < len(ids) {
		return nil, fail(404, "No such user")
	}
	if inactive {
		return nil, fail(422, "That user is not active")
	}
	return names, nil
}

// dayOf keeps the day the user picked: projects.due_date is a date, not its
// UTC shift.
func dayOf(b body, key string) *string {
	if b.nullish(key) {
		return nil
	}
	s, _ := b.str(key)
	s = s[:10]
	return &s
}

type createdProject struct {
	Kind       string `json:"kind"`
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Role       string `json:"role"`
	DivisionID int64  `json:"divisionId"`
}

type projectNotice struct {
	ProjectID   int64  `json:"projectId"`
	ProjectName string `json:"projectName"`
	ActorID     int64  `json:"actorId"`
}

func memberAdded(db *sql.DB, to []int64, projectID int64, projectName string, actor int64) {
	notify(db, to, "project_member_added", notificationData{ActorID: actor, ProjectID: &projectID, ProjectName: &projectName})
}

// createProject: a division's admin or supervisor creates a project and
// owns it (0010). It starts as `planning`.
func (s *server) createProject(c fiber.Ctx) error {
	actor := viewer(c)
	b, err := readBody(c)
	if err != nil {
		return err
	}
	members, err := readMembers(b["members"], actor.ID)
	if err != nil {
		return err
	}
	divisionID, ok := b.integer("divisionId")
	if !ok {
		return bad("divisionId must be a division id")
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
		description = &d
	}
	if !b.nullish("dueDate") {
		if _, ok := parseDue(b["dueDate"]); !ok {
			return bad("dueDate must be an ISO 8601 date")
		}
	}
	if lead, err := isLead(s.db, divisionID, actor.ID); err != nil {
		return err
	} else if !lead {
		return fail(403, "Only a division admin or supervisor can create a project")
	}
	ids := make([]int64, len(members))
	for i, m := range members {
		ids[i] = m.userID
	}
	names, err := activeUsers(s.db, ids)
	if err != nil {
		return err
	}
	due := dayOf(b, "dueDate")

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO projects (name, description, due_date, creator_id, division_id, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 'planning', UTC_TIMESTAMP(), UTC_TIMESTAMP())`, name, description, due, actor.ID, divisionID)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	p := projectRef{ID: id, Name: name, DivisionID: divisionID}
	if _, err := tx.Exec(`INSERT INTO project_members (project_id, user_id, role, invited_by, created_at, updated_at)
		VALUES (?, ?, 'owner', NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP())`, id, actor.ID); err != nil {
		return err
	}
	if err := logActivity(tx, logEntry{Actor: actor, Action: "project.created", SubjectType: "project", SubjectID: id, SubjectLabel: name,
		DivisionID: divisionID, ProjectID: &id, Changes: struct {
			DueDate *string `json:"dueDate"`
		}{due}}); err != nil {
		return err
	}
	// Members picked in the create sheet (v2-A12): added as by POST /members.
	for _, m := range members {
		if _, err := tx.Exec(`INSERT INTO project_members (project_id, user_id, role, invited_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())`, id, m.userID, m.role, actor.ID); err != nil {
			return err
		}
		if err := logActivity(tx, memberLog(actor, p, "member.added", idName{m.userID, names[m.userID]}, struct {
			Role string `json:"role"`
		}{m.role})); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if len(members) > 0 {
		memberAdded(s.db, ids, id, name, actor.ID)
	}
	return c.Status(201).JSON(createdProject{"project", id, name, "owner", divisionID})
}

type projectInfo struct {
	ID             int64   `json:"id"`
	Name           string  `json:"name"`
	Status         string  `json:"status"`
	Description    *string `json:"description"`
	DueDate        *string `json:"dueDate"`
	Division       idName  `json:"division"`
	Owner          *idName `json:"owner"`
	PersonInCharge *idName `json:"personInCharge"`
	MemberCount    int64   `json:"memberCount"`
	Counts         struct {
		Waiting    int64 `json:"waiting"`
		InProgress int64 `json:"in_progress"`
		Review     int64 `json:"review"`
		Done       int64 `json:"done"`
	} `json:"counts"`
}

// getProject is Info (v2-A13): the project, who runs it, and how far along
// it is. The counts are of top-level tasks that aren't archived; sub-tasks
// don't count, as on Home.
func (s *server) getProject(c fiber.Ctx) error {
	id, _, _, err := s.projectViewer(c)
	if err != nil {
		return err
	}
	var p projectInfo
	if err := s.db.QueryRow(`SELECT p.id, p.name, p.status, p.description, p.due_date, d.id, d.name,
			(SELECT COUNT(*) FROM project_members WHERE project_id = p.id)
		FROM projects p JOIN divisions d ON d.id = p.division_id WHERE p.id = ?`, id).
		Scan(&p.ID, &p.Name, &p.Status, &p.Description, &p.DueDate, &p.Division.ID, &p.Division.Name, &p.MemberCount); err != nil {
		return err
	}
	// The first to join in the role, if there are several.
	person := func(role string) (*idName, error) {
		var u idName
		err := s.db.QueryRow(`SELECT u.id, u.name FROM project_members m JOIN users u ON u.id = m.user_id
			WHERE m.project_id = ? AND m.role = ? ORDER BY m.id LIMIT 1`, id, role).Scan(&u.ID, &u.Name)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return &u, err
	}
	if p.Owner, err = person("owner"); err != nil {
		return err
	}
	if p.PersonInCharge, err = person("person-in-charge"); err != nil {
		return err
	}
	rows, err := s.db.Query(`SELECT status, COUNT(*) FROM tasks
		WHERE project_id = ? AND parent_id IS NULL AND cancelled_date IS NULL GROUP BY status`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n int64
		if err := rows.Scan(&status, &n); err != nil {
			return err
		}
		switch status {
		case "waiting":
			p.Counts.Waiting = n
		case "in_progress":
			p.Counts.InProgress = n
		case "review":
			p.Counts.Review = n
		case "done":
			p.Counts.Done = n
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return c.JSON(p)
}

// editProject (v2-A13): the name, description and due date. The owner and a
// person-in-charge may, as they run the team; a cancelled project is
// read-only (0029).
func (s *server) editProject(c fiber.Ctx) error {
	id, _, myRole, err := s.projectViewer(c)
	if err != nil {
		return err
	}
	b, err := readBody(c)
	if err != nil {
		return err
	}
	if !manages(myRole) {
		return fail(403, "Only the owner or a person-in-charge can edit the project")
	}
	var old struct {
		name                 string
		description, dueDate *string
		divisionID           int64
	}
	if err := s.db.QueryRow("SELECT name, description, due_date, division_id FROM projects WHERE id = ?", id).
		Scan(&old.name, &old.description, &old.dueDate, &old.divisionID); err != nil {
		return err
	}
	if err := assertProjectOpen(s.db, &id); err != nil {
		return err
	}
	name, description, dueDate := old.name, old.description, old.dueDate
	if b.has("name") {
		n, ok := b.str("name")
		if !ok || strings.TrimSpace(n) == "" {
			return bad("name must be a non-empty string")
		}
		name = strings.TrimSpace(n)
	}
	if b.has("description") {
		d, ok := b.str("description")
		if !b.isNull("description") && !ok {
			return bad("description must be a string or null")
		}
		description = nil
		if d = strings.TrimSpace(d); d != "" {
			description = &d
		}
	}
	if b.has("dueDate") {
		if !b.isNull("dueDate") {
			if _, ok := parseDue(b["dueDate"]); !ok {
				return bad("dueDate must be an ISO 8601 date or null")
			}
		}
		// projects.due_date is a date: keep the day picked, not its UTC shift.
		dueDate = dayOf(b, "dueDate")
	}
	changes := newObject()
	pair := func(a, b *string) []any {
		v := func(p *string) any {
			if p == nil {
				return nil
			}
			return *p
		}
		return []any{v(a), v(b)}
	}
	if name != old.name {
		changes.set("name", []any{old.name, name})
	}
	if !samePtr(description, old.description) {
		changes.set("description", pair(old.description, description))
	}
	if !samePtr(dueDate, old.dueDate) {
		changes.set("dueDate", pair(old.dueDate, dueDate))
	}
	if len(changes.keys) > 0 {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec("UPDATE projects SET name = ?, description = ?, due_date = ?, updated_at = UTC_TIMESTAMP() WHERE id = ?",
			name, description, dueDate, id); err != nil {
			return err
		}
		if err := logActivity(tx, logEntry{Actor: viewer(c), Action: "project.updated", SubjectType: "project", SubjectID: id, SubjectLabel: name,
			DivisionID: old.divisionID, ProjectID: &id, Changes: changes}); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return c.JSON(struct {
		ID          int64   `json:"id"`
		Name        string  `json:"name"`
		Description *string `json:"description"`
		DueDate     *string `json:"dueDate"`
	}{id, name, description, dueDate})
}

func samePtr(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// setProjectStatus is a status change by the owner alone (0029), logged as action.
func (s *server) setProjectStatus(c fiber.Ctx, from, to, action string) error {
	id, _, myRole, err := s.projectViewer(c)
	if err != nil {
		return err
	}
	if myRole == nil || *myRole != "owner" {
		return fail(403, "Only the owner can do this")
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
	res, err := tx.Exec("UPDATE projects SET status = ?, updated_at = UTC_TIMESTAMP() WHERE id = ? AND status "+from, to, id)
	if err != nil {
		return err
	}
	wrote, err := logIfOne(tx, res, logEntry{Actor: viewer(c), Action: action, SubjectType: "project", SubjectID: id, SubjectLabel: p.Name,
		DivisionID: p.DivisionID, ProjectID: &id})
	if err != nil {
		return err
	}
	if !wrote {
		if to == "cancelled" {
			return fail(409, "The project is already cancelled")
		}
		return fail(409, "The project is not cancelled")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return c.JSON(struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
	}{id, to})
}

// cancelProject (0029): the owner only. The project turns read-only, open
// tasks keep their status, and it leaves Home (/tabs). Reopening is for the web.
func (s *server) cancelProject(c fiber.Ctx) error {
	return s.setProjectStatus(c, "<> 'cancelled'", "cancelled", "project.cancelled")
}

func (s *server) reopenProject(c fiber.Ctx) error {
	return s.setProjectStatus(c, "= 'cancelled'", "in_progress", "project.reopened")
}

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
