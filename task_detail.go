package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
)

// getTask and Task Detail.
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
	// Left out where they are only counted, in the Discussion list.
	Files []mediaFile `json:"files,omitzero"`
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
	files, err := s.commentFiles(c, "a.task_id = ?", t.ID)
	if err != nil {
		return err
	}
	rows, err := s.db.Query(`SELECT c.id, u.id, u.name, u.avatar, COALESCE(c.comment, ''), c.created_at FROM comments c JOIN users u ON u.id = c.user_id
		WHERE c.task_id = ? AND c.deleted_at IS NULL ORDER BY c.created_at, c.id`, t.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		m := commentOut{Files: []mediaFile{}}
		var commentID int64
		if err := rows.Scan(&commentID, &m.Author.ID, &m.Author.Name, &m.Author.Avatar, &m.Body, &m.CreatedAt); err != nil {
			rows.Close()
			return err
		}
		s.sign(c, &m.Author)
		m.CreatedAt = iso(m.CreatedAt)
		m.Files = append(m.Files, files[commentID]...)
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
