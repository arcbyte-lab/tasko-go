package main

import (
	"database/sql"
	"encoding/json"
)

// The activity log (arcbyte decision 0014): one activity_logs row per team
// change, written in the change's transaction. Ported from tasko-cloudflare
// src/activity.ts. D1 put the row in the change's batch, guarded by
// `changes() = 1` and naming a new row by last_insert_rowid(); here the
// caller checks RowsAffected (logIfOne) and passes LastInsertId as the id.

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

type logEntry struct {
	Actor        user
	Action       string
	SubjectType  string
	SubjectID    int64
	SubjectLabel string
	DivisionID   int64
	ProjectID    *int64
	TargetUserID *int64
	// Changes is written as JSON, in its own field order: a struct, or an
	// *object for keys chosen at run time.
	Changes any
}

// logActivity writes e. Acting on yourself has no target.
func logActivity(ex execer, e logEntry) error {
	target := e.TargetUserID
	if target != nil && *target == e.Actor.ID {
		target = nil
	}
	var changes *string
	if e.Changes != nil {
		var s string
		if o, ok := e.Changes.(*object); ok {
			s = compactJSON(o)
		} else {
			b, err := json.Marshal(e.Changes)
			if err != nil {
				return err
			}
			s = string(b)
		}
		changes = &s
	}
	_, err := ex.Exec(`INSERT INTO activity_logs (actor_id, actor_name, action, subject_type, subject_id, subject_label, division_id, project_id,
			target_user_id, changes, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, UTC_TIMESTAMP())`,
		e.Actor.ID, e.Actor.Name, e.Action, e.SubjectType, e.SubjectID, e.SubjectLabel, e.DivisionID, e.ProjectID, target, changes)
	return err
}

// logIfOne writes the entries only if res, the change before them, hit
// exactly one row: D1's guarded rows. It answers whether it wrote them.
func logIfOne(ex execer, res sql.Result, entries ...logEntry) (bool, error) {
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	for _, e := range entries {
		if err := logActivity(ex, e); err != nil {
			return false, err
		}
	}
	return true, nil
}

// leadsDivision is SQL: user v is an admin or supervisor of division d, who
// open its log (0014). d and v are SQL expressions from this codebase.
func leadsDivision(d, v string) string {
	return "EXISTS (SELECT 1 FROM division_members m WHERE m.division_id = " + d + " AND m.user_id = " + v + " AND m.role_type IN ('admin', 'supervisor'))"
}

// managesProject is SQL: user v owns or is in charge of project p; leading
// its division is not enough.
func managesProject(p, v string) string {
	return "EXISTS (SELECT 1 FROM project_members m WHERE m.project_id = " + p + " AND m.user_id = " + v + " AND m.role IN ('owner', 'person-in-charge'))"
}

// opensLog: whether me opens the log of a task in the tab, or of the tab itself.
func opensLog(db *sql.DB, kind string, id, me int64) (bool, error) {
	cond := leadsDivision("?", "?")
	if kind == "project" {
		cond = managesProject("?", "?")
	}
	var ok bool
	err := db.QueryRow("SELECT "+cond, id, me).Scan(&ok)
	return ok, err
}
