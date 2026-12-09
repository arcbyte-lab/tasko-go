package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"
)

// The pieces of tasko-cloudflare src/tasks.ts that projects use too. v2-A31
// adds the task routes here.

func bad(message string) error { return fail(400, message) }

// body is a request's JSON object, its fields left raw so a handler can tell
// a missing field from a null, a string from a number.
type body map[string]json.RawMessage

// readBody: null, an array, a bare value or bad JSON is a 400.
func readBody(c fiber.Ctx) (body, error) {
	raw := bytes.TrimSpace(c.Body())
	var b body
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &b) != nil {
		return nil, bad("The body must be a JSON object")
	}
	return b, nil
}

// has is JavaScript's `key in body`.
func (b body) has(key string) bool { _, ok := b[key]; return ok }

// isNull: present, and null.
func (b body) isNull(key string) bool { return b.has(key) && string(b[key]) == "null" }

// nullish is `body[key] == null`: missing or null.
func (b body) nullish(key string) bool { return !b.has(key) || b.isNull(key) }

func (b body) str(key string) (string, bool) { return rawString(b[key]) }

func (b body) integer(key string) (int64, bool) { return rawInteger(b[key]) }

func rawString(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// rawInteger is JavaScript's Number.isInteger on a JSON value: 3 and 3.0 are,
// "3" is not. One past int64 is one no row has.
func rawInteger(raw json.RawMessage) (int64, bool) {
	var n json.Number
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) || json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	f, err := n.Float64()
	if err != nil || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, false
	}
	if f >= math.MaxInt64 || f <= math.MinInt64 {
		return -1, true
	}
	return int64(f), true
}

// numParam reads a route's `:name{[0-9]+}`: anything else is no route.
func numParam(c fiber.Ctx, name string) (int64, error) {
	raw := c.Params(name)
	if !isDigits(raw) {
		return 0, errNoRoute
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		id = -1
	}
	return id, nil
}

var duePattern = regexp.MustCompile(`^(\d{4})-(\d\d)-(\d\d)(T\d\d:\d\d(:\d\d(\.\d+)?)?(Z|[+-]\d\d:\d\d)?)?$`)

// parseDue reads a strict ISO 8601 date or date-time, as tasko-cloudflare's
// does: no 'March 5', no Feb 30 rolled into March. Without an offset it is
// UTC, as on Workers.
func parseDue(raw json.RawMessage) (time.Time, bool) {
	s, ok := rawString(raw)
	if !ok || !duePattern.MatchString(s) {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02", "2006-01-02T15:04", "2006-01-02T15:04Z07:00", "2006-01-02T15:04:05", "2006-01-02T15:04:05Z07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// assertProjectOpen: a cancelled project is read-only (0029).
func assertProjectOpen(db *sql.DB, projectID *int64) error {
	if projectID == nil {
		return nil
	}
	var status string
	err := db.QueryRow("SELECT status FROM projects WHERE id = ?", *projectID).Scan(&status)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if status == "cancelled" {
		return fail(409, "This project is cancelled")
	}
	return nil
}

// nextTaskCode is SQL for a division's next task code, `PREFIX-0001` on: one
// past the highest number in use. prefix is a SQL expression for the
// division's prefix. D1's `printf('%04d', n)` pads and never cuts; LPAD cuts,
// so 10000 and up are left as they are. A code whose tail isn't a number
// counts as 0, as D1's cast made it, without casting it (an error in an
// INSERT under MySQL's strict mode).
func nextTaskCode(prefix string) string {
	n := `(1 + COALESCE((SELECT MAX(CAST(SUBSTRING(x.code, CHAR_LENGTH(` + prefix + `) + 2) AS UNSIGNED)) FROM tasks x
		WHERE SUBSTRING(x.code, 1, CHAR_LENGTH(` + prefix + `) + 1) = CONCAT(` + prefix + `, '-')
		AND SUBSTRING(x.code, CHAR_LENGTH(` + prefix + `) + 2) REGEXP '^[0-9]+$'), 0))`
	return `CONCAT(` + prefix + `, '-', IF(` + n + ` < 10000, LPAD(` + n + `, 4, '0'), ` + n + `))`
}
