package main

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// Login, the bearer token, and the viewer's own account, ported from
// tasko-cloudflare src/auth.ts.

type user struct {
	ID                 int64   `json:"id"`
	Name               string  `json:"name"`
	Email              string  `json:"email"`
	Avatar             *string `json:"avatar"`
	MustChangePassword bool    `json:"mustChangePassword"`
}

// tokenDays is how long a login lasts.
const tokenDays = 30

// minPassword is the shortest new password (v2-A4).
const minPassword = 8

// dummyHash is checked when the email is unknown, so that answer takes as
// long as a wrong password.
var dummyHash = fmt.Sprintf("pbkdf2_sha256$%d$%s==$%s=", passwordIterations, strings.Repeat("A", 22), strings.Repeat("A", 43))

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// readLooseBody is c.req.json() in Hono, with a bad body as nil: the fields as
// raw JSON, so a handler can tell a missing field from a null or a number.
func readLooseBody(c fiber.Ctx) map[string]json.RawMessage {
	var body map[string]json.RawMessage
	if json.Unmarshal(c.Body(), &body) != nil {
		return nil
	}
	return body
}

// stringField is the field as a string, and whether it was one.
func stringField(body map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := body[key]
	if !ok {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func viewer(c fiber.Ctx) user       { return c.Locals("user").(user) }
func viewerToken(c fiber.Ctx) int64 { return c.Locals("tokenId").(int64) }

func (s *server) login(c fiber.Ctx) error {
	body := readLooseBody(c)
	email, ok1 := stringField(body, "email")
	password, ok2 := stringField(body, "password")
	if !ok1 || !ok2 {
		return fail(400, "email and password are required")
	}
	var u user
	var stored string
	var active, mcp int
	err := s.db.QueryRow("SELECT id, name, email, avatar, password, is_active, must_change_password FROM users WHERE email = ?", email).
		Scan(&u.ID, &u.Name, &u.Email, &u.Avatar, &stored, &active, &mcp)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	found := err == nil
	if !found {
		stored = dummyHash
	}
	ok := verifyPassword(password, stored)
	if !found || !ok || active == 0 {
		return fail(401, "Invalid email or password")
	}
	raw := make([]byte, 32)
	rand.Read(raw)
	token := hex.EncodeToString(raw)
	if _, err := s.db.Exec(fmt.Sprintf(`INSERT INTO personal_access_tokens (tokenable_type, tokenable_id, name, token, expires_at, created_at, updated_at)
		VALUES ('user', ?, 'app', ?, UTC_TIMESTAMP() + INTERVAL %d DAY, UTC_TIMESTAMP(), UTC_TIMESTAMP())`, tokenDays), u.ID, sha256Hex(token)); err != nil {
		return err
	}
	// Enforced by requirePasswordChanged until POST /me/password clears it.
	u.MustChangePassword = mcp == 1
	return c.JSON(fiber.Map{"token": token, "user": u})
}

// tokenPattern is the token Hono's bearerAuth accepts.
var tokenPattern = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

// unauthorized answers as Hono's bearerAuth does: the status, its plain-text
// message, and a WWW-Authenticate challenge.
func unauthorized(c fiber.Ctx, status int, challenge, message string) error {
	c.Set("WWW-Authenticate", challenge)
	return fail(status, message)
}

// requireUser lets through a live token of an active user: every route but
// the health check, login and signed media links.
func (s *server) requireUser(c fiber.Ctx) error {
	header := c.Get("Authorization")
	if header == "" {
		return unauthorized(c, 401, `Bearer realm=""`, "Unauthorized")
	}
	token := ""
	if strings.HasPrefix(strings.ToLower(header), "bearer") && len(header) > 6 && header[6] == ' ' {
		token = strings.TrimLeft(header[6:], " \t\n\r")
	}
	if token == "" || !tokenPattern.MatchString(token) {
		return unauthorized(c, 400, `Bearer error="invalid_request"`, "Bad Request")
	}
	var u user
	var tokenID int64
	var mcp int
	err := s.db.QueryRow(`SELECT t.id, u.id, u.name, u.email, u.avatar, u.must_change_password FROM personal_access_tokens t
		JOIN users u ON u.id = t.tokenable_id AND t.tokenable_type = 'user'
		WHERE t.token = ? AND u.is_active = 1 AND (t.expires_at IS NULL OR t.expires_at > UTC_TIMESTAMP())`, sha256Hex(token)).
		Scan(&tokenID, &u.ID, &u.Name, &u.Email, &u.Avatar, &mcp)
	if errors.Is(err, sql.ErrNoRows) {
		return unauthorized(c, 401, `Bearer error="invalid_token"`, "Unauthorized")
	}
	if err != nil {
		return err
	}
	// At most one write an hour per token, not one per request.
	if _, err := s.db.Exec(`UPDATE personal_access_tokens SET last_used_at = UTC_TIMESTAMP()
		WHERE id = ? AND (last_used_at IS NULL OR last_used_at < UTC_TIMESTAMP() - INTERVAL 1 HOUR)`, tokenID); err != nil {
		return err
	}
	u.MustChangePassword = mcp == 1
	c.Locals("user", u)
	c.Locals("tokenId", tokenID)
	return c.Next()
}

// requirePasswordChanged: while must_change_password is set (0037), only
// GET /me, the password change and logout answer; everything else is 403
// with a code the app acts on.
func requirePasswordChanged(c fiber.Ctx) error {
	open := (c.Method() == "GET" && c.Path() == "/me") || (c.Method() == "POST" && c.Path() == "/me/password")
	if viewer(c).MustChangePassword && !open {
		return c.Status(403).JSON(fiber.Map{"error": "password_change_required"})
	}
	return c.Next()
}

func (s *server) logout(c fiber.Ctx) error {
	if _, err := s.db.Exec("DELETE FROM personal_access_tokens WHERE id = ?", viewerToken(c)); err != nil {
		return err
	}
	return c.SendStatus(204)
}

func getMe(c fiber.Ctx) error { return c.JSON(viewer(c)) }

// changePassword keeps this login, signs out every other one, and clears
// must_change_password.
func (s *server) changePassword(c fiber.Ctx) error {
	body := readLooseBody(c)
	current, ok1 := stringField(body, "current")
	next, ok2 := stringField(body, "new")
	if !ok1 || !ok2 {
		return fail(400, "current and new are required")
	}
	// JavaScript counts a string's length in UTF-16 units.
	if utf16Len(next) < minPassword {
		return fail(400, fmt.Sprintf("the new password needs at least %d characters", minPassword))
	}
	if next == current {
		return fail(400, "the new password must differ from the current one")
	}
	u := viewer(c)
	var stored string
	err := s.db.QueryRow("SELECT password FROM users WHERE id = ?", u.ID).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err != nil || !verifyPassword(current, stored) {
		return fail(401, "The current password is wrong")
	}
	hash, err := hashPassword(next)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE users SET password = ?, must_change_password = 0, updated_at = UTC_TIMESTAMP() WHERE id = ?", hash, u.ID); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM personal_access_tokens WHERE tokenable_type = 'user' AND tokenable_id = ? AND id <> ?", u.ID, viewerToken(c)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return c.SendStatus(204)
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// emailPattern is loose on purpose: an @ with something either side and a dot after it.
var emailPattern = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)

// patchMe changes the name, the email, or both (v2-A9, 0031). A changed email
// ends every login of the user, this one too (0039); a name alone doesn't.
// Role and division are set by an admin, so anything else is ignored.
func (s *server) patchMe(c fiber.Ctx) error {
	body := readLooseBody(c)
	u := viewer(c)
	field := func(key, current string) string {
		if _, present := body[key]; !present {
			return current
		}
		v, _ := stringField(body, key)
		return strings.TrimSpace(v)
	}
	name, email := field("name", u.Name), field("email", u.Email)
	if name == "" {
		return fail(400, "the name must not be empty")
	}
	if !emailPattern.MatchString(email) {
		return fail(400, "the email is not a valid address")
	}
	var taken int
	err := s.db.QueryRow("SELECT 1 FROM users WHERE email = ? AND id <> ?", email, u.ID).Scan(&taken)
	if err == nil {
		return fail(409, "That email is already in use")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// The same address in another case is not a change.
	emailChanged := strings.ToLower(email) != strings.ToLower(u.Email)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE users SET name = ?, email = ?, updated_at = UTC_TIMESTAMP() WHERE id = ?", name, email, u.ID); err != nil {
		return err
	}
	if emailChanged {
		if _, err := tx.Exec("DELETE FROM personal_access_tokens WHERE tokenable_type = 'user' AND tokenable_id = ?", u.ID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	u.Name, u.Email = name, email
	return c.JSON(u)
}

type userRef struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

// searchUsers: active users whose name or email contains q, for the member
// picker. Ordered by name in binary order, as D1 orders text.
func (s *server) searchUsers(c fiber.Ctx) error {
	q := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.TrimSpace(c.Query("q")))
	rows, err := s.db.Query(`SELECT id, name, email FROM users
		WHERE is_active = 1 AND (name LIKE ? ESCAPE '!' OR email LIKE ? ESCAPE '!')
		ORDER BY name COLLATE utf8mb4_bin, id LIMIT 20`, "%"+q+"%", "%"+q+"%")
	if err != nil {
		return err
	}
	defer rows.Close()
	list := []userRef{}
	for rows.Next() {
		var u userRef
		if err := rows.Scan(&u.ID, &u.Name, &u.Email); err != nil {
			return err
		}
		list = append(list, u)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return c.JSON(list)
}
