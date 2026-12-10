package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gofiber/fiber/v3"
)

// The tests run against a real MySQL database, which they wipe: the server's
// settings (.env) with TEST_DB_NAME as the database, DB_NAME + "_test" by
// default.
var (
	testDB       *sql.DB
	testApp      *fiber.App
	testMediaDir string
	testServer   *server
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
	mediaDir, err := os.MkdirTemp("", "tasko-media-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	testMediaDir = mediaDir
	testServer = &server{db: db, cfg: config{mediaDir: mediaDir, mediaURLKey: "test-media-key"}}
	testApp = newApp(testServer)
	code := m.Run()
	os.RemoveAll(mediaDir)
	os.Exit(code)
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

// resetDB empties every table but migrations, resets the ids and seeds
// seed.sql, as tasko-cloudflare's apply-migrations.ts does before each test.
func resetDB(t *testing.T) {
	t.Helper()
	conn, err := testDB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := emptyTables(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	if err := execSeed(t.Context(), conn, "seed.sql"); err != nil {
		t.Fatal(err)
	}
}

// login answers a token for email, whose password is "password".
func login(t *testing.T, email string) string {
	t.Helper()
	status, body := call(t, "POST", "/auth/login", "", map[string]string{"email": email, "password": "password"})
	if status != 200 {
		t.Fatalf("login %s = %d %s", email, status, body)
	}
	var out struct{ Token string }
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.Token == "" {
		t.Fatalf("login %s: %s", email, body)
	}
	return out.Token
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
	files, _ := fs.Glob(migrations, "migrations/*.sql")
	if applied != len(files) {
		t.Fatalf("migrations applied = %d, want %d", applied, len(files))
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
	if applied != len(files) {
		t.Fatalf("after a second run, migrations applied = %d, want %d", applied, len(files))
	}
}

func TestHealth(t *testing.T) {
	status, body := call(t, "GET", "/", "", nil)
	if status != 200 || body != `{"ok":true}` {
		t.Fatalf("GET / = %d %q", status, body)
	}
}

func TestNoRouteIsHonosNotFound(t *testing.T) {
	resetDB(t)
	token := login(t, "mira@arcbyte.dev")
	for _, tc := range []struct{ method, path string }{{"GET", "/nope"}, {"POST", "/"}} {
		status, body := call(t, tc.method, tc.path, token, nil)
		if status != 404 || body != "404 Not Found" {
			t.Errorf("%s %s = %d %q, want 404 \"404 Not Found\"", tc.method, tc.path, status, body)
		}
		// Hono checks the token first: without one, an unknown path is 401.
		if status, _ := call(t, tc.method, tc.path, "", nil); status != 401 {
			t.Errorf("%s %s without a token = %d, want 401", tc.method, tc.path, status)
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
	mustExec("INSERT INTO users (id, name, email, password) VALUES (101, 'Xena', 'xena@example.com', 'x'), (102, 'Yara', 'yara@example.com', 'x')")
	mustExec("INSERT INTO divisions (id, prefix, name, slug) VALUES (101, 'XX', 'xx', 'xx')")
	mustExec("INSERT INTO projects (id, name, creator_id, division_id) VALUES (101, 'Launch', 101, 101)")
	mustExec("INSERT INTO project_members (project_id, user_id, role) VALUES (101, 101, 'owner'), (101, 102, 'member')")

	if _, err := testDB.Exec("INSERT INTO users (name, email, password) VALUES ('Xena 2', 'XENA@example.com', 'x')"); err == nil {
		t.Error("an email that differs only in case was accepted; MySQL's collation compares emails ignoring case, as D1's queries do with collate nocase")
	}
	if _, err := testDB.Exec("UPDATE project_members SET role = 'owner' WHERE user_id = 102"); err == nil {
		t.Error("a second owner was accepted (0023: exactly one owner)")
	}
	if _, err := testDB.Exec("INSERT INTO tasks (code, division_id, creator_id, name, required_proof_type) VALUES ('XX-0001', 101, 101, 'x', 'video')"); err == nil {
		t.Error("a proof rule other than image, file or link was accepted")
	}

	mustExec("INSERT INTO tasks (code, division_id, creator_id, name, due_date) VALUES ('XX-0001', 101, 101, 'x', '2026-12-09 02:00:00')")
	var due, status string
	var priority int
	if err := testDB.QueryRow("SELECT due_date, status, priority_level FROM tasks WHERE code = 'XX-0001'").Scan(&due, &status, &priority); err != nil {
		t.Fatal(err)
	}
	if due != "2026-12-09 02:00:00" || status != "waiting" || priority != 2 {
		t.Errorf("task = %q %q %d, want D1's text date and defaults", due, status, priority)
	}
	var start string
	mustExec("UPDATE projects SET start_date = '2026-12-09' WHERE id = 101")
	if err := testDB.QueryRow("SELECT start_date FROM projects WHERE id = 101").Scan(&start); err != nil {
		t.Fatal(err)
	}
	if start != "2026-12-09" {
		t.Errorf("a DATE reads back as %q, want 2026-12-09", start)
	}
}
