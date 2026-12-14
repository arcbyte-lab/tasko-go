package main

import (
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// The Discussion list (H13): one row per task with a comment, in the
// viewer's tabs, newest comment first. A discussion is the task's comment
// thread; the thread itself is GET /tasks/:id/detail and sending is
// POST /tasks/:id/comments. Ported from tasko-cloudflare src/discussions.ts.

type discussion struct {
	TaskID int64      `json:"taskId"`
	Code   *string    `json:"code"`
	Name   string     `json:"name"`
	Tab    tabRef     `json:"tab"`
	Last   commentOut `json:"last"`
	// How many files the last comment has; with no text, the app says so.
	LastFiles int64 `json:"lastFiles"`
	Unread    int64 `json:"unread"`
	// Its project is cancelled (0029): the thread reads, it takes no reply.
	ReadOnly bool `json:"readOnly"`
}

func (s *server) getDiscussions(c fiber.Ctx) error {
	me := viewer(c).ID
	q := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.TrimSpace(c.Query("q"))) + "%"
	// The code is case-sensitive (migration 0003) but D1's LIKE never was,
	// so the search compares it ignoring case.
	// An unread comment is someone else's, newer than the viewer's last read
	// (D1 compared with '' when there was none; an early date does it here).
	rows, err := s.db.Query(`SELECT t.id, t.code, t.name,
			CASE WHEN t.project_id IS NULL THEN 'division' ELSE 'project' END,
			COALESCE(t.project_id, t.division_id),
			COALESCE((SELECT p.name FROM projects p WHERE p.id = t.project_id), (SELECT d.name FROM divisions d WHERE d.id = t.division_id)),
			COALESCE((SELECT p.status = 'cancelled' FROM projects p WHERE p.id = t.project_id), 0),
			u.id, u.name, u.avatar, COALESCE(c.comment, ''), c.created_at,
			(SELECT COUNT(*) FROM attachments a WHERE a.comment_id = c.id),
			(SELECT COUNT(*) FROM comments x
				WHERE x.task_id = t.id AND x.deleted_at IS NULL AND x.user_id <> ?
				AND x.created_at > COALESCE((SELECT r.last_read_at FROM discussion_reads r WHERE r.user_id = ? AND r.task_id = t.id), '1000-01-01'))
		FROM tasks t
		JOIN comments c ON c.id = (SELECT MAX(y.id) FROM comments y WHERE y.task_id = t.id AND y.deleted_at IS NULL)
		JOIN users u ON u.id = c.user_id
		WHERE t.cancelled_date IS NULL
			AND ((t.project_id IS NOT NULL AND EXISTS (SELECT 1 FROM projects p WHERE p.id = t.project_id AND `+visibleProject+`))
				OR (t.project_id IS NULL AND EXISTS (SELECT 1 FROM divisions d WHERE d.id = t.division_id AND `+visibleDivision+`)))
			AND (t.name LIKE ? ESCAPE '!' OR t.code COLLATE utf8mb4_0900_ai_ci LIKE ? ESCAPE '!')
		ORDER BY c.id DESC LIMIT 100`, me, me, me, me, q, q)
	if err != nil {
		return err
	}
	defer rows.Close()
	list := []discussion{}
	unread := 0
	for rows.Next() {
		var d discussion
		var readOnly int
		if err := rows.Scan(&d.TaskID, &d.Code, &d.Name, &d.Tab.Kind, &d.Tab.ID, &d.Tab.Name, &readOnly,
			&d.Last.Author.ID, &d.Last.Author.Name, &d.Last.Author.Avatar, &d.Last.Body, &d.Last.CreatedAt, &d.LastFiles, &d.Unread); err != nil {
			return err
		}
		s.sign(c, &d.Last.Author)
		d.ReadOnly = readOnly == 1
		d.Last.CreatedAt = iso(d.Last.CreatedAt)
		if d.Unread > 0 {
			unread++
		}
		list = append(list, d)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// The rail's badge counts chats with something unread, not messages.
	return c.JSON(struct {
		Unread      int          `json:"unread"`
		Discussions []discussion `json:"discussions"`
	}{unread, list})
}

// readDiscussion: opening a conversation reads everything in it up to now.
func (s *server) readDiscussion(c fiber.Ctx) error {
	t, err := s.teamTask(c)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(`INSERT INTO discussion_reads (user_id, task_id, last_read_at) VALUES (?, ?, UTC_TIMESTAMP()) AS new
		ON DUPLICATE KEY UPDATE last_read_at = new.last_read_at`, viewer(c).ID, t.ID); err != nil {
		return err
	}
	return c.SendStatus(204)
}

// The four activity logs (0014): one table, filtered per log, newest
// first. Only leads open them; a user also opens their own. Ported from
// tasko-cloudflare src/logs.ts.

const logPage = 50

// logVisibleRow: a user log shows a lead only the rows a log they open
// would: a division's own rows, its projects' project and member rows, and
// the projects they manage. The viewer is ?.
var logVisibleRow = `(((l.project_id IS NULL OR l.action LIKE 'project.%' OR l.action LIKE 'member.%') AND ` + leadsDivision("l.division_id", "?") + `)
	OR (l.project_id IS NOT NULL AND ` + managesProject("l.project_id", "?") + `))`

type logItem struct {
	ID      int64           `json:"id"`
	Action  string          `json:"action"`
	Actor   logActor        `json:"actor"`
	Subject logSubject      `json:"subject"`
	Target  *idName         `json:"target"`
	Tab     logTab          `json:"tab"`
	Changes json.RawMessage `json:"changes"`
	Created *string         `json:"createdAt"`
}

type logActor struct {
	ID   *int64  `json:"id"`
	Name *string `json:"name"`
}

type logSubject struct {
	Type  string `json:"type"`
	ID    int64  `json:"id"`
	Label string `json:"label"`
}

type logTab struct {
	Kind string  `json:"kind"`
	ID   *int64  `json:"id"`
	Name *string `json:"name"`
}

// logPageOf answers one page of rows matching where, with its args.
func (s *server) logPageOf(c fiber.Ctx, where string, args ...any) error {
	before, hasBefore := c.Queries()["before"]
	if hasBefore && !isDigits(before) {
		return bad("before must be a log id")
	}
	query := `SELECT l.id, l.action, l.actor_id, l.actor_name, l.subject_type, l.subject_id, l.subject_label, l.division_id, l.project_id,
			l.changes, l.created_at, t.id, t.name,
			CASE WHEN l.project_id IS NULL THEN d.name ELSE p.name END
		FROM activity_logs l
			LEFT JOIN users t ON t.id = l.target_user_id
			LEFT JOIN projects p ON p.id = l.project_id
			LEFT JOIN divisions d ON d.id = l.division_id
		WHERE ` + where
	if hasBefore {
		query += " AND l.id < ?"
		args = append(args, before)
	}
	rows, err := s.db.Query(query+" ORDER BY l.id DESC LIMIT ?", append(args, logPage+1)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	items := []logItem{}
	for rows.Next() {
		var r logItem
		var divisionID, projectID, targetID *int64
		var targetName, changes *string
		if err := rows.Scan(&r.ID, &r.Action, &r.Actor.ID, &r.Actor.Name, &r.Subject.Type, &r.Subject.ID, &r.Subject.Label, &divisionID, &projectID,
			&changes, &r.Created, &targetID, &targetName, &r.Tab.Name); err != nil {
			return err
		}
		if targetID != nil {
			r.Target = &idName{*targetID, strOr(targetName)}
		}
		r.Tab.Kind, r.Tab.ID = "division", divisionID
		if projectID != nil {
			r.Tab.Kind, r.Tab.ID = "project", projectID
		}
		r.Changes = json.RawMessage("null")
		if changes != nil {
			r.Changes = json.RawMessage(*changes)
		}
		r.Created = iso(r.Created)
		items = append(items, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var next *int64
	if len(items) > logPage {
		items = items[:logPage]
		next = &items[logPage-1].ID
	}
	return c.JSON(struct {
		Items []logItem `json:"items"`
		Next  *int64    `json:"next"`
	}{items, next})
}

func strOr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func leadsOnly() error { return fail(403, "Only a lead can open this log") }

func (s *server) taskLog(c fiber.Ctx) error {
	t, err := s.teamTask(c)
	if err != nil {
		return err
	}
	kind, tabID := t.tab()
	if ok, err := opensLog(s.db, kind, tabID, viewer(c).ID); err != nil {
		return err
	} else if !ok {
		return leadsOnly()
	}
	return s.logPageOf(c, "l.subject_type = 'task' AND l.subject_id = ?", t.ID)
}

func (s *server) tabLog(c fiber.Ctx, kind, where string) error {
	id, err := numParam(c, "id")
	if err != nil {
		return err
	}
	me := viewer(c).ID
	if err := assertMember(s.db, kind, id, me); err != nil {
		return err
	}
	if ok, err := opensLog(s.db, kind, id, me); err != nil {
		return err
	} else if !ok {
		return leadsOnly()
	}
	return s.logPageOf(c, where, id)
}

func (s *server) projectLog(c fiber.Ctx) error {
	return s.tabLog(c, "project", "l.project_id = ?")
}

// divisionLog: its own tab's rows, and its projects' project and member
// rows; not the tasks inside them.
func (s *server) divisionLog(c fiber.Ctx) error {
	return s.tabLog(c, "division", "l.division_id = ? AND (l.project_id IS NULL OR l.action LIKE 'project.%' OR l.action LIKE 'member.%')")
}

// userLog: what they did and what was done to them; opened by them, or a
// lead of one of their divisions.
func (s *server) userLog(c fiber.Ctx) error {
	id, err := numParam(c, "id")
	if err != nil {
		return err
	}
	me := viewer(c).ID
	var one int
	if err := s.db.QueryRow("SELECT 1 FROM users WHERE id = ?", id).Scan(&one); err == sql.ErrNoRows {
		return fail(404, "No such user")
	} else if err != nil {
		return err
	}
	if id != me {
		err := s.db.QueryRow("SELECT 1 FROM division_members m WHERE m.user_id = ? AND "+leadsDivision("m.division_id", "?")+" LIMIT 1", id, me).Scan(&one)
		if err == sql.ErrNoRows {
			return fail(403, "Only they or a lead of their division can open this log")
		} else if err != nil {
			return err
		}
		return s.logPageOf(c, "(l.actor_id = ? OR l.target_user_id = ?) AND "+logVisibleRow, id, id, me, me)
	}
	return s.logPageOf(c, "(l.actor_id = ? OR l.target_user_id = ?)", id, id)
}
