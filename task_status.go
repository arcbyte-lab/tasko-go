package main

import "github.com/gofiber/fiber/v3"

// Moving team and personal tasks between statuses.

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
	driveID    *string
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
		if _, err := tx.Exec(`INSERT INTO proofs (task_id, user_id, file, drive_file_id, kind, original_name, size, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())`, t.ID, me.ID, proof.file, proof.driveID, proof.kind, proof.name, proof.size); err != nil {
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
