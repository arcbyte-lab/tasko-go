package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"

	"github.com/gofiber/fiber/v3"
)

// The bell (0038), and notify, which the routes that change things call.
// Ported from tasko-cloudflare src/notifications.ts.

// notificationData is `notifications.data`. Field order is the JSON's, as
// notify() writes it in tasko-cloudflare.
type notificationData struct {
	ActorID     int64   `json:"actorId"`
	TaskID      *int64  `json:"taskId,omitempty"`
	TaskName    *string `json:"taskName,omitempty"`
	Approved    *bool   `json:"approved,omitempty"`
	ProjectID   *int64  `json:"projectId,omitempty"`
	ProjectName *string `json:"projectName,omitempty"`
}

func str(p *string) string {
	if p == nil {
		return "undefined" // what a template string shows for a missing field
	}
	return *p
}

// notificationText is `notifications.type`, and the sentence the bell shows
// for it.
var notificationText = map[string]func(actor string, d notificationData) string{
	"task_assigned":         func(a string, d notificationData) string { return a + " assigned you " + str(d.TaskName) },
	"task_review_requested": func(a string, d notificationData) string { return a + " sent " + str(d.TaskName) + " for review" },
	"task_reviewed": func(a string, d notificationData) string {
		verb := "rejected"
		if d.Approved != nil && *d.Approved {
			verb = "approved"
		}
		return a + " " + verb + " " + str(d.TaskName)
	},
	"project_member_added": func(a string, d notificationData) string { return a + " added you to " + str(d.ProjectName) },
}

func uuid4() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// notify writes one notification of kind to each of userIDs but the actor.
// It runs after the change has committed, so a failure here is logged, not
// returned: the change stands and only the notification is lost.
// ponytail: a failed write drops the notification; write it in the change's
// transaction if one must never be lost.
func notify(db *sql.DB, userIDs []int64, kind string, data notificationData) {
	seen := map[int64]bool{data.ActorID: true}
	var to []int64
	for _, id := range userIDs {
		if !seen[id] {
			seen[id] = true
			to = append(to, id)
		}
	}
	if len(to) == 0 {
		return
	}
	body, _ := json.Marshal(data)
	err := func() error {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, id := range to {
			if _, err := tx.Exec(`INSERT INTO notifications (id, type, notifiable_type, notifiable_id, data, created_at, updated_at)
				VALUES (?, ?, 'user', ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())`, uuid4(), kind, id, string(body)); err != nil {
				return err
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		log.Printf("notify failed %s %v: %v", kind, to, err)
	}
}

// notificationLimit is how many the bell shows.
// ponytail: newest 100 only; add a cursor on created_at when someone needs older ones.
const notificationLimit = 100

type notification struct {
	ID        string  `json:"id"`
	Text      string  `json:"text"`
	CreatedAt *string `json:"createdAt"`
	Actor     *person `json:"actor"`
	ReadAt    *string `json:"readAt"`
	TaskID    *int64  `json:"taskId"`
	ProjectID *int64  `json:"projectId"`
}

func (s *server) getNotifications(c fiber.Ctx) error {
	rows, err := s.db.Query(`SELECT n.id, n.type, n.data, n.created_at, n.read_at, u.id, u.name, u.avatar
		FROM notifications n LEFT JOIN users u ON u.id = CAST(JSON_EXTRACT(n.data, '$.actorId') AS SIGNED)
		WHERE n.notifiable_type = 'user' AND n.notifiable_id = ?
		ORDER BY n.created_at DESC, n.seq DESC
		LIMIT ?`, viewer(c).ID, notificationLimit)
	if err != nil {
		return err
	}
	defer rows.Close()
	list := []notification{}
	for rows.Next() {
		var n notification
		var kind, raw string
		var actorID *int64
		var actorName, actorAvatar *string
		if err := rows.Scan(&n.ID, &kind, &raw, &n.CreatedAt, &n.ReadAt, &actorID, &actorName, &actorAvatar); err != nil {
			return err
		}
		var data notificationData
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			return err
		}
		name := "Someone"
		if actorName != nil {
			name = *actorName
		}
		n.Text = kind
		// What the row opens (0038): its task, or the project it added you
		// to. An unknown type reads as itself and opens nothing.
		if text, known := notificationText[kind]; known {
			n.Text = text(name, data)
			n.TaskID, n.ProjectID = data.TaskID, data.ProjectID
		}
		if actorID != nil {
			n.Actor = &person{*actorID, *actorName, s.avatarURL(c, *actorID, actorAvatar)}
		}
		n.CreatedAt, n.ReadAt = iso(n.CreatedAt), iso(n.ReadAt)
		list = append(list, n)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return c.JSON(list)
}

func (s *server) readAllNotifications(c fiber.Ctx) error {
	if _, err := s.db.Exec(`UPDATE notifications SET read_at = UTC_TIMESTAMP()
		WHERE notifiable_type = 'user' AND notifiable_id = ? AND read_at IS NULL`, viewer(c).ID); err != nil {
		return err
	}
	return c.SendStatus(204)
}

func (s *server) readNotification(c fiber.Ctx) error {
	res, err := s.db.Exec(`UPDATE notifications SET read_at = COALESCE(read_at, UTC_TIMESTAMP())
		WHERE id = ? AND notifiable_type = 'user' AND notifiable_id = ?`, c.Params("id"), viewer(c).ID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fail(404, "No such notification")
	}
	return c.SendStatus(204)
}
