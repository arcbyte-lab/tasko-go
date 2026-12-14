package main

// Image and file proofs (v2-A18, 0030): POST /tasks/:id/proof takes the
// file as the raw request body, checks it (files.go), saves it (drive.go), and
// sends the task to review, as a link does on the status route. The file is
// saved before the move's transaction starts, so a slow Drive holds no lock.

import (
	"path/filepath"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// proofName is the file's own name from ?name=, without folders or control
// characters, or "proof" with the extension when none is given.
func proofName(raw, ext string) string {
	name := strings.ToValidUTF8(raw[strings.LastIndexAny(raw, `/\`)+1:], "")
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, name))
	if len(name) > 200 {
		name = strings.ToValidUTF8(name[len(name)-200:], "") // the cut may split a letter
	}
	if name == "" || name == "." || name == ".." {
		return "proof" + ext
	}
	return name
}

// imageTitle is an image's name without its extension, as tasko-app shows it:
// the file kept is a JPEG, whatever came in.
func imageTitle(name string) string {
	if title := strings.TrimSuffix(name, filepath.Ext(name)); title != "" {
		return title
	}
	return "image"
}

func (s *server) postProof(c fiber.Ctx) error {
	t, err := s.liveTask(c)
	if err != nil {
		return err
	}
	var saved *newProof
	err = s.move(c, t, "review", func() (*newProof, error) {
		rule := ""
		if t.RequiredProofType != nil {
			rule = *t.RequiredProofType
		}
		if rule != "image" && rule != "file" {
			return nil, fail(422, "This task takes a link as its proof, not an upload")
		}
		ext, body, err := proofFile(rule, proofName(c.Query("name"), ""), c.Body())
		if err != nil {
			return nil, err
		}
		// Checked again after the upload; here it saves the wait for one that
		// can't go through (0028).
		if err := s.assertSubtasksDone("tasks", t.ID, "review"); err != nil {
			return nil, err
		}
		key, err := fileKey(s.db, t, "proofs", ext)
		if err != nil {
			return nil, err
		}
		driveID, err := s.saveFile(key, body)
		if err != nil {
			return nil, err
		}
		name, size := proofName(c.Query("name"), ext), int64(len(body))
		if rule == "image" {
			name = imageTitle(name)
		}
		saved = &newProof{kind: rule, file: key, driveID: driveID, name: &name, size: &size}
		return saved, nil
	})
	// The move failed after the file was saved: nothing points to it.
	if err != nil && saved != nil {
		s.removeFile(saved.file, saved.driveID)
	}
	return err
}
