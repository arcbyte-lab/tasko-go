package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gofiber/fiber/v3"
)

// The tests run against a real MySQL database, which they wipe: the server's
// settings (.env) with TEST_DB_NAME as the database, DB_NAME + "_test" by
// default.
var (
	testDB  *sql.DB
	testApp *fiber.App
)

func TestMain(m *testing.M) {
	cfg := configFromEnv()
	name := envOr("TEST_DB_NAME", cfg.db.DBName+"_test")
	if name == cfg.db.DBName {
		fmt.Fprintln(os.Stderr, "TEST_DB_NAME is the server's database; the tests would wipe it")
		os.Exit(1)
	}
	cfg.db.DBName = name
	db, err := openDB(cfg.db)
	if err == nil {
		err = dropAllTables(db)
	}
	if err == nil {
		err = migrate(db)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	testDB = db
	testApp = newApp(&server{db: db, cfg: config{mediaDir: os.TempDir(), mediaURLKey: "test-media-key"}})
	os.Exit(m.Run())
}

func tableNames(db *sql.DB) ([]string, error) {
	rows, err := db.Query("SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}

func dropAllTables(db *sql.DB) error {
	names, err := tableNames(db)
	if err != nil {
		return err
	}
	for _, n := range names {
		if _, err := db.Exec("SET FOREIGN_KEY_CHECKS = 0; DROP TABLE `" + n + "`; SET FOREIGN_KEY_CHECKS = 1"); err != nil {
			return err
		}
	}
	return nil
}

// resetDB empties every table but migrations and resets the ids, as
// tasko-cloudflare's apply-migrations.ts does before each test.
// ponytail: the seed is added here by v2-A27.
func resetDB(t *testing.T) {
	t.Helper()
	names, err := tableNames(testDB)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := testDB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec := func(q string) {
		if _, err := conn.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec("SET FOREIGN_KEY_CHECKS = 0")
	for _, n := range names {
		if n != "migrations" {
			exec("TRUNCATE TABLE `" + n + "`")
		}
	}
	exec("SET FOREIGN_KEY_CHECKS = 1")
}

// call sends a request to the app, as token's user when token is not empty,
// with body as JSON when it is not nil. It answers the status and the body.
func call(t *testing.T, method, path, token string, body any) (int, string) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := testApp.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(b)
}

func TestMigrateAppliesTheBaselineOnce(t *testing.T) {
	var applied int
	if err := testDB.QueryRow("SELECT COUNT(*) FROM migrations").Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied != 1 {
		t.Fatalf("migrations applied = %d, want 1", applied)
	}
	names, err := tableNames(testDB)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 18 { // the 17 D1 tables and migrations
		t.Fatalf("tables = %v, want 18", names)
	}

	if err := migrate(testDB); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if err := testDB.QueryRow("SELECT COUNT(*) FROM migrations").Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied != 1 {
		t.Fatalf("after a second run, migrations applied = %d, want 1", applied)
	}
}

func TestHealth(t *testing.T) {
	status, body := call(t, "GET", "/", "", nil)
	if status != 200 || body != `{"ok":true}` {
		t.Fatalf("GET / = %d %q", status, body)
	}
}

func TestNoRouteIsHonosNotFound(t *testing.T) {
	for _, tc := range []struct{ method, path string }{{"GET", "/nope"}, {"POST", "/"}} {
		status, body := call(t, tc.method, tc.path, "", nil)
		if status != 404 || body != "404 Not Found" {
			t.Errorf("%s %s = %d %q, want 404 \"404 Not Found\"", tc.method, tc.path, status, body)
		}
	}
}

func TestErrorShapes(t *testing.T) {
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler})
	app.Get("/fail", func(c fiber.Ctx) error { return fail(422, "Cannot move a task from done to waiting") })
	app.Get("/boom", func(c fiber.Ctx) error { return fmt.Errorf("a bug") })
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"/fail", "Cannot move a task from done to waiting", 422},
		{"/boom", "Internal Server Error", 500},
	} {
		res, err := app.Test(httptest.NewRequest("GET", tc.path, nil))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != tc.status || string(b) != tc.body {
			t.Errorf("GET %s = %d %q, want %d %q", tc.path, res.StatusCode, b, tc.status, tc.body)
		}
	}
}

func TestSchemaKeepsD1Rules(t *testing.T) {
	resetDB(t)
	mustExec := func(q string) {
		t.Helper()
		if _, err := testDB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec("INSERT INTO users (id, name, email, password) VALUES (1, 'Mira', 'mira@arcbyte.dev', 'x'), (2, 'Ana', 'ana@arcbyte.dev', 'x')")
	mustExec("INSERT INTO divisions (id, prefix, name, slug) VALUES (1, 'IT', 'Tech', 'tech')")
	mustExec("INSERT INTO projects (id, name, creator_id, division_id) VALUES (1, 'Launch', 1, 1)")
	mustExec("INSERT INTO project_members (project_id, user_id, role) VALUES (1, 1, 'owner'), (1, 2, 'member')")

	if _, err := testDB.Exec("INSERT INTO users (name, email, password) VALUES ('Mira 2', 'MIRA@arcbyte.dev', 'x')"); err == nil {
		t.Error("an email that differs only in case was accepted; MySQL's collation compares emails ignoring case, as D1's queries do with collate nocase")
	}
	if _, err := testDB.Exec("UPDATE project_members SET role = 'owner' WHERE user_id = 2"); err == nil {
		t.Error("a second owner was accepted (0023: exactly one owner)")
	}
	if _, err := testDB.Exec("INSERT INTO tasks (code, division_id, creator_id, name, required_proof_type) VALUES ('IT-0001', 1, 1, 'x', 'video')"); err == nil {
		t.Error("a proof rule other than image, file or link was accepted")
	}

	mustExec("INSERT INTO tasks (code, division_id, creator_id, name, due_date) VALUES ('IT-0001', 1, 1, 'x', '2026-12-09 02:00:00')")
	var due, status string
	var priority int
	if err := testDB.QueryRow("SELECT due_date, status, priority_level FROM tasks WHERE code = 'IT-0001'").Scan(&due, &status, &priority); err != nil {
		t.Fatal(err)
	}
	if due != "2026-12-09 02:00:00" || status != "waiting" || priority != 2 {
		t.Errorf("task = %q %q %d, want D1's text date and defaults", due, status, priority)
	}
	var start string
	mustExec("UPDATE projects SET start_date = '2026-12-09' WHERE id = 1")
	if err := testDB.QueryRow("SELECT start_date FROM projects WHERE id = 1").Scan(&start); err != nil {
		t.Fatal(err)
	}
	if start != "2026-12-09" {
		t.Errorf("a DATE reads back as %q, want 2026-12-09", start)
	}
}
