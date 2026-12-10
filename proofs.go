package main

// Image and file proofs (v2-A18, 0030): POST /tasks/:id/proof takes the
// file as the raw request body, keeps it in MEDIA_DIR/proofs/, and sends
// the task to review, as a link does on the status route.

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
)

const proofMaxBytes = 10 << 20

var imageExt = map[string]string{"image/jpeg": ".jpg", "image/png": ".png"}

// proofName is the file's own name from ?name=, without folders or control
// characters, or "proof" with the extension when none is given.
func proofName(raw, ext string) string {
	name := raw[strings.LastIndexAny(raw, `/\`)+1:]
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, name))
	if len(name) > 200 {
		name = name[len(name)-200:]
	}
	if name == "" || name == "." || name == ".." {
		return "proof" + ext
	}
	return name
}

func (s *server) postProof(c fiber.Ctx) error {
	t, err := s.liveTask(c)
	if err != nil {
		return err
	}
	var written string
	err = s.move(c, t, "review", func() (*newProof, error) {
		rule := ""
		if t.RequiredProofType != nil {
			rule = *t.RequiredProofType
		}
		if rule != "image" && rule != "file" {
			return nil, fail(422, "This task takes a link as its proof, not an upload")
		}
		body := c.Body()
		if len(body) == 0 {
			return nil, bad("The proof is empty")
		}
		if len(body) > proofMaxBytes {
			return nil, fail(413, "The proof must be 10 MB or less")
		}
		ext := strings.ToLower(filepath.Ext(proofName(c.Query("name"), "")))
		if rule == "image" {
			var ok bool
			if ext, ok = imageExt[http.DetectContentType(body)]; !ok {
				return nil, fail(415, "This task's proof must be a JPG or PNG")
			}
		}
		// The stored key keeps only a short, plain extension; the name keeps the rest.
		if len(ext) > 10 || strings.ContainsAny(ext, ` "'\`) {
			ext = ""
		}
		key := fmt.Sprintf("proofs/%d/%d-%d%s", t.ID, viewer(c).ID, time.Now().UnixNano(), ext)
		path := filepath.Join(s.cfg.mediaDir, filepath.FromSlash(key))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			return nil, err
		}
		written = path
		name, size := proofName(c.Query("name"), ext), int64(len(body))
		return &newProof{kind: rule, file: key, name: &name, size: &size}, nil
	})
	// The move failed after the file was written: nothing points to it.
	if err != nil && written != "" {
		os.Remove(written)
	}
	return err
}
