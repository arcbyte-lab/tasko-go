package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// Ported from tasko-cloudflare: seed.test.ts, cases.test.ts (what needs no
// route), variants.test.ts, variants-sql.test.ts (what needs no route) and
// users-sql.test.ts. The route cases move to v2-A28 and v2-A29.

func one[T any](t *testing.T, query string, args ...any) T {
	t.Helper()
	var v T
	if err := testDB.QueryRow(query, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}

func column[T any](t *testing.T, query string, args ...any) []T {
	t.Helper()
	rows, err := testDB.Query(query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

// execAll runs SQL text on one connection, as the seed commands do.
func execAll(t *testing.T, sql string) {
	t.Helper()
	conn, err := testDB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

// --- seed.sql (seed.test.ts) ---

func TestSeedReadsTheSeededUsers(t *testing.T) {
	resetDB(t)
	got := column[string](t, "SELECT name FROM users ORDER BY id")
	want := []string{"Mira", "Ana", "Budi", "Citra", "Dimas", "Eka", "Fajar"}
	if !slices.Equal(got, want) {
		t.Fatalf("users = %v, want %v", got, want)
	}
}

func TestSeedRejectsATaskStatusOutsideTheFour(t *testing.T) {
	resetDB(t)
	if _, err := testDB.Exec("UPDATE tasks SET status = 'cancelled' WHERE id = 1"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "check") {
		t.Fatalf("err = %v, want a check constraint error", err)
	}
}

func TestSeedGivesEachTestAFreshDatabase(t *testing.T) {
	t.Run("delete one", func(t *testing.T) {
		resetDB(t)
		if _, err := testDB.Exec("DELETE FROM users WHERE id = 7"); err != nil {
			t.Fatal(err)
		}
		if n := one[int](t, "SELECT COUNT(*) FROM users"); n != 6 {
			t.Fatalf("users = %d, want 6", n)
		}
	})
	t.Run("all back", func(t *testing.T) {
		resetDB(t)
		if n := one[int](t, "SELECT COUNT(*) FROM users"); n != 7 {
			t.Fatalf("users = %d, want 7", n)
		}
	})
}

func TestSeedPutsDueDatesInTheTeamsDay(t *testing.T) {
	resetDB(t)
	// Task 2 is due in 3 days, at midnight of the team's day (UTC+7).
	got := one[string](t, "SELECT DATE_FORMAT(due_date + INTERVAL 7 HOUR, '%Y-%m-%d %H:%i') FROM tasks WHERE id = 2")
	if want := teamDay(3) + " 00:00"; got != want {
		t.Fatalf("due = %s, want %s", got, want)
	}
}

// teamDay is the team's date (UTC+7) n days from today.
func teamDay(n int) string {
	return time.Now().UTC().Add(7*time.Hour).AddDate(0, 0, n).Format("2006-01-02")
}

func TestSeedPasswordsStillVerify(t *testing.T) {
	resetDB(t)
	stored := one[string](t, "SELECT password FROM users WHERE email = 'mira@arcbyte.dev'")
	if !verifyPassword("password", stored) {
		t.Fatal("Mira's seeded hash does not verify \"password\"")
	}
	if verifyPassword("wrong", stored) || verifyPassword("password", "not-a-hash") {
		t.Fatal("a wrong password or a malformed hash verified")
	}
}

// --- cases.sql and calendar.sql (cases.test.ts, what needs no route) ---

func TestCasesAndCalendarLoadOnTheSeed(t *testing.T) {
	resetDB(t)
	conn, err := testDB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := execSeed(t.Context(), conn, "cases.sql", "calendar.sql"); err != nil {
		t.Fatal(err)
	}
	if got := one[int](t, "SELECT must_change_password FROM users WHERE email = 'gita@arcbyte.dev'"); got != 1 {
		t.Error("Gita must change her password")
	}
	if got := one[int](t, "SELECT is_active FROM users WHERE email = 'hadi@arcbyte.dev'"); got != 0 {
		t.Error("Hadi is inactive")
	}
	if got := one[string](t, "SELECT comment FROM comments WHERE deleted_at IS NOT NULL LIMIT 1"); got != "Deleted, so it never shows." {
		t.Errorf("deleted comment = %q", got)
	}
	// The calendar has a task on every day from 15 back to 15 ahead.
	days := one[int](t, "SELECT COUNT(DISTINCT DATE(due_date + INTERVAL 7 HOUR)) FROM tasks WHERE id >= 100")
	if days != 31 {
		t.Errorf("calendar days = %d, want 31", days)
	}
}

// --- the users tool (users-sql.test.ts) ---

func TestUsersCreatesUsersWhoMustChangeTheirPassword(t *testing.T) {
	resetDB(t)
	statements, generated, err := usersSQL(usersInput{Users: []newUser{
		{Name: "Gita O'Brien", Email: "gita@example.com", Password: "s3cret!"},
		{Name: "Hadi", Email: "hadi@example.com"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	execAll(t, strings.Join(statements, "\n"))
	var name, hash string
	var mcp int
	if err := testDB.QueryRow("SELECT name, password, must_change_password FROM users WHERE email = 'gita@example.com'").Scan(&name, &hash, &mcp); err != nil {
		t.Fatal(err)
	}
	if name != "Gita O'Brien" || mcp != 1 || !verifyPassword("s3cret!", hash) {
		t.Errorf("Gita = %q, must change %d, password verifies %v", name, mcp, verifyPassword("s3cret!", hash))
	}
	if len(generated) != 1 || generated["hadi@example.com"] == "" {
		t.Fatalf("generated = %v, want Hadi's only", generated)
	}
	hash = one[string](t, "SELECT password FROM users WHERE email = 'hadi@example.com'")
	if !verifyPassword(generated["hadi@example.com"], hash) {
		t.Error("Hadi's generated password does not verify")
	}
}

func TestUsersCreatesDivisionsAndPutsUsersInThem(t *testing.T) {
	resetDB(t)
	statements, _, err := usersSQL(usersInput{
		Divisions: []newDivision{{Prefix: "FIN", Name: "Finance Ops"}},
		Users: []newUser{
			{Name: "Ika", Email: "ika@example.com", Password: "p", Divisions: map[string]string{"FIN": "admin"}},
			{Name: "Joko", Email: "joko@example.com", Password: "p"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	execAll(t, strings.Join(statements, "\n"))
	if got := one[string](t, "SELECT CONCAT(name, '/', slug) FROM divisions WHERE prefix = 'FIN'"); got != "Finance Ops/finance-ops" {
		t.Errorf("division = %s", got)
	}
	got := column[string](t, `SELECT CONCAT(u.email, ' ', m.role_type) FROM division_members m
		JOIN users u ON u.id = m.user_id JOIN divisions d ON d.id = m.division_id WHERE d.prefix = 'FIN'`)
	if !slices.Equal(got, []string{"ika@example.com admin"}) {
		t.Errorf("members = %v", got)
	}
}

func TestUsersRefusesBadInput(t *testing.T) {
	user := func(divisions map[string]string) newUser {
		return newUser{Name: "x", Email: "x@example.com", Password: "p", Divisions: divisions}
	}
	fin := []newDivision{{Prefix: "FIN", Name: "Finance"}}
	for _, c := range []struct {
		in   usersInput
		want string
	}{
		{usersInput{Users: []newUser{{Name: "x", Email: "nope"}}}, "name and an email"},
		{usersInput{Divisions: fin, Users: []newUser{user(map[string]string{"NOPE": "admin"})}}, "no division with prefix NOPE"},
		{usersInput{Divisions: fin, Users: []newUser{user(map[string]string{"FIN": "boss"})}}, "role must be one of"},
	} {
		if _, _, err := usersSQL(c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("err = %v, want %q", err, c.want)
		}
	}
	in, err := parseUsersInput([]byte(`[{"name":"Mira","email":"mira@example.com"}]`))
	if err != nil || len(in.Users) != 1 {
		t.Errorf("a plain list = %v, %v", in, err)
	}
}
