package main

// The profile photo (v2-A10, 0039): PUT /me/avatar keeps a JPG or PNG in
// MEDIA_DIR, as Media's files are, and every user payload carries a signed
// link to it, or null. users.avatar holds the file's key under MEDIA_DIR.

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/gofiber/fiber/v3"
)

const avatarMaxBytes = 5 << 20

// person is another user as a payload shows them: with their photo's link.
// Scan the stored key into Avatar, then sign it before answering.
type person struct {
	ID     int64   `json:"id"`
	Name   string  `json:"name"`
	Avatar *string `json:"avatar"`
}

// avatarURL turns a stored photo key into a signed link, or nil without one.
func (s *server) avatarURL(c fiber.Ctx, userID int64, key *string) *string {
	if key == nil || *key == "" {
		return nil
	}
	link := signedURL(s.cfg.mediaURLKey, c.BaseURL(), fmt.Sprintf("avatar-%d", userID), time.Now())
	return &link
}

func (s *server) sign(c fiber.Ctx, p *person) {
	if p != nil {
		p.Avatar = s.avatarURL(c, p.ID, p.Avatar)
	}
}

// signedUser is the viewer as /me, login and PATCH /me send them.
func (s *server) signedUser(c fiber.Ctx, u user) user {
	u.Avatar = s.avatarURL(c, u.ID, u.Avatar)
	return u
}

func (s *server) getMe(c fiber.Ctx) error { return c.JSON(s.signedUser(c, viewer(c))) }

// putAvatar takes the photo as the raw request body. Its type is read from
// the bytes, not from Content-Type. It is kept as a small upright JPEG, which
// drops its GPS position (v2-A40). A new photo replaces the old one.
func (s *server) putAvatar(c fiber.Ctx) error {
	me := viewer(c)
	body := c.Body()
	if len(body) > avatarMaxBytes {
		return fail(413, "The photo must be 5 MB or less")
	}
	if kind := http.DetectContentType(body); kind != "image/jpeg" && kind != "image/png" {
		return fail(415, "The photo must be a JPG or PNG")
	}
	body, err := shrinkImage(body)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("avatars/%d-%d.jpg", me.ID, time.Now().UnixNano())
	path := filepath.Join(s.cfg.mediaDir, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		return err
	}
	var old *string
	err = s.db.QueryRow("SELECT avatar FROM users WHERE id = ?", me.ID).Scan(&old)
	if err == nil {
		_, err = s.db.Exec("UPDATE users SET avatar = ?, updated_at = UTC_TIMESTAMP() WHERE id = ?", key, me.ID)
	}
	if err != nil {
		os.Remove(path)
		return err
	}
	// ponytail: two uploads at once can leave one stray file; harmless, sweep MEDIA_DIR/avatars if it ever matters.
	if old != nil && *old != key && filepath.IsLocal(filepath.FromSlash(*old)) {
		os.Remove(filepath.Join(s.cfg.mediaDir, filepath.FromSlash(*old)))
	}
	me.Avatar = &key
	return c.JSON(s.signedUser(c, me))
}
