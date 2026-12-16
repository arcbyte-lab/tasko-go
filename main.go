// tasko-go: the Tasko v2 API, ported from tasko-cloudflare (Hono, D1) to
// Fiber v3 and MySQL. It answers the same routes with the same JSON.
package main

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/gofiber/fiber/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

type config struct {
	host        string
	port        string
	db          *mysql.Config
	mediaDir    string
	mediaURLKey string
	// Google Drive (0042): both, or neither to keep files on disk only.
	driveCredentials string
	driveFolder      string
}

// configFromEnv reads the environment, after .env if there is one (a
// variable already set wins over .env).
func configFromEnv() config {
	loadDotEnv(".env")
	db := mysql.NewConfig()
	db.Net = "tcp"
	db.Addr = envOr("DB_HOST", "localhost") + ":" + envOr("DB_PORT", "3306")
	db.DBName = envOr("DB_NAME", "tasko_db")
	db.User = envOr("DB_USER", "root")
	db.Passwd = os.Getenv("DB_PASSWORD")
	return config{
		host:        envOr("SERVER_HOST", ""),
		port:        envOr("SERVER_PORT", "9000"),
		db:          db,
		mediaDir:    envOr("MEDIA_DIR", "media"),
		mediaURLKey: os.Getenv("MEDIA_URL_KEY"),

		driveCredentials: os.Getenv("GOOGLE_DRIVE_CREDENTIALS"),
		driveFolder:      os.Getenv("GOOGLE_DRIVE_FOLDER_ID"),
	}
}

// loadDotEnv sets each KEY=VALUE line of path that is not set already.
// Blank lines and # comments are skipped; no quoting or expansion.
func loadDotEnv(path string) {
	body, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(body), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		key = strings.TrimSpace(key)
		if !ok || strings.HasPrefix(key, "#") {
			continue
		}
		if _, set := os.LookupEnv(key); !set {
			os.Setenv(key, strings.TrimSpace(value))
		}
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// openDB opens MySQL the way the SQL expects it: UTC, dates read back as the
// text D1 stored ('YYYY-MM-DD HH:MM:SS'), rows matched counted as D1 counts
// them, and several statements per Exec for the migrations and the seed.
func openDB(cfg *mysql.Config) (*sql.DB, error) {
	cfg = cfg.Clone()
	cfg.ParseTime = false
	cfg.MultiStatements = true
	// RowsAffected counts the rows a statement matched, not only those whose
	// values changed: D1's changes() does, and the routes rely on it (marking
	// a read notification read again is a 204, not a 404).
	cfg.ClientFoundRows = true
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	cfg.Params["time_zone"] = "'+00:00'"
	cfg.Params["charset"] = "utf8mb4"
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, err
	}
	return db, db.Ping()
}

// migrate applies every migrations/*.sql not yet in the migrations table, in
// name order. MySQL commits DDL as it goes, so a file that fails halfway is
// fixed by hand; files are never edited once applied.
func migrate(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS migrations (
		name VARCHAR(255) PRIMARY KEY,
		applied_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP)`); err != nil {
		return err
	}
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, path := range names {
		name := strings.TrimPrefix(path, "migrations/")
		var done int
		if err := db.QueryRow("SELECT COUNT(*) FROM migrations WHERE name = ?", name).Scan(&done); err != nil {
			return err
		}
		if done > 0 {
			continue
		}
		body, err := migrations.ReadFile(path)
		if err != nil {
			return err
		}
		if _, err := db.Exec(string(body)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if _, err := db.Exec("INSERT INTO migrations (name) VALUES (?)", name); err != nil {
			return err
		}
	}
	return nil
}

// fail is Hono's HTTPException: the status, and the message as the
// plain-text body.
func fail(status int, message string) error { return fiber.NewError(status, message) }

// errNoRoute is what the last handler answers: no route matched the path and
// method. Hono answers that 404 "404 Not Found", also for a known path with
// another method, where Fiber would answer 405.
var errNoRoute = errors.New("no route")

// errorHandler answers in Hono's shapes: no route is 404 "404 Not Found"; an
// HTTPException is its status and message; anything else is logged and
// answered 500 "Internal Server Error".
func errorHandler(c fiber.Ctx, err error) error {
	if errors.Is(err, errNoRoute) {
		return c.Status(fiber.StatusNotFound).SendString("404 Not Found")
	}
	var fe *fiber.Error
	if errors.As(err, &fe) {
		return c.Status(fe.Code).SendString(fe.Message)
	}
	log.Printf("%s %s: %v", c.Method(), c.Path(), err)
	return c.Status(fiber.StatusInternalServerError).SendString("Internal Server Error")
}

type server struct {
	db    *sql.DB
	cfg   config
	drive *driveStore // nil: files are under MEDIA_DIR only
}

func newApp(s *server) *fiber.App {
	// The body limit is well above a 5 MB photo (PUT /me/avatar) and a
	// 10 MB proof (POST /tasks/:id/proof), so a phone's full-size photo
	// still gets the route's 413 and its message.
	// Past it, Fiber drops the connection without an answer.
	// A comment's files (POST /tasks/:id/comments) get more, and only they do.
	app := fiber.New(fiber.Config{ErrorHandler: errorHandler, BodyLimit: 32 << 20})
	app.Server().HeaderReceived = commentBodySize

	// Public: a health check for uptime probes, and login.
	app.Get("/", func(c fiber.Ctx) error { return c.JSON(fiber.Map{"ok": true}) })
	app.Post("/auth/login", s.login)
	// Logout checks its own token and comes before the password-change
	// check, so a user who must change it can still log out (0037).
	app.Post("/auth/logout", s.requireUser, s.logout)
	// A signed link is its own permission (A5), so files are served before login.
	app.Get("/media/files/:id", s.serveMediaFile)
	// Every route below needs a login, and unknown paths too, as in Hono:
	// without a token they are 401, not 404.
	app.Use(s.requireUser)
	app.Use(requirePasswordChanged)

	app.Get("/me", s.getMe)
	app.Put("/me/avatar", s.putAvatar)
	app.Post("/me/password", s.changePassword)
	app.Patch("/me", s.patchMe)
	app.Get("/users", s.searchUsers)
	app.Get("/tabs", s.getTabs)
	app.Get("/tabs/:kind/:id/tasks", s.getTabTasks)
	app.Get("/tabs/:kind/:id/members", s.getTabMembers)
	app.Post("/tabs/:kind/:id/tasks", s.createTask)
	app.Patch("/tasks/:id", s.editTask)
	app.Patch("/personal-tasks/:id", s.editPersonalTask)
	app.Post("/tasks/:id/subtasks", s.addSubtask)
	app.Post("/personal-tasks/:id/subtasks", s.addPersonalSubtask)
	app.Patch("/tasks/:id/subtasks/:subId", s.editSubtask)
	app.Delete("/tasks/:id/subtasks/:subId", s.deleteSubtask)
	app.Patch("/personal-tasks/:id/subtasks/:subId", s.editPersonalSubtask)
	app.Delete("/personal-tasks/:id/subtasks/:subId", s.deletePersonalSubtask)
	app.Patch("/tasks/:id/status", s.moveTask)
	app.Post("/tasks/:id/proof", s.postProof)
	app.Patch("/personal-tasks/:id/status", s.movePersonalTask)
	app.Get("/tasks/:id", s.getTask)
	app.Get("/tasks/:id/detail", s.taskDetail)
	app.Get("/personal-tasks/:id/detail", s.personalTaskDetail)
	app.Post("/tasks/:id/archive", s.archiveTask)
	app.Post("/tasks/:id/comments", s.addComment)
	app.Post("/tasks/:id/reviews", s.reviewTask)
	app.Post("/tasks/:id/deadline-requests", s.requestDeadline)
	app.Get("/notifications", s.getNotifications)
	app.Post("/notifications/read-all", s.readAllNotifications)
	app.Post("/notifications/:id/read", s.readNotification)
	app.Post("/projects", s.createProject)
	app.Get("/projects/:id", s.getProject)
	app.Patch("/projects/:id", s.editProject)
	app.Post("/projects/:id/cancel", s.cancelProject)
	app.Post("/projects/:id/reopen", s.reopenProject)
	app.Post("/projects/:id/clone", s.cloneProject)
	app.Post("/projects/:id/members", s.addMember)
	app.Patch("/projects/:id/members/:userId", s.setMemberRole)
	app.Delete("/projects/:id/members/:userId", s.removeMember)
	app.Get("/tasks/:id/activity", s.taskLog)
	app.Get("/projects/:id/activity", s.projectLog)
	app.Get("/divisions/:id/activity", s.divisionLog)
	app.Get("/users/:id/activity", s.userLog)
	app.Get("/discussions", s.getDiscussions)
	app.Post("/discussions/:id/read", s.readDiscussion)
	app.Get("/media/folders", s.mediaFolders)
	app.Get("/media/folders/:kind/:id", s.mediaFolder)
	app.Get("/media/tasks/:id/files", s.taskFiles)
	app.Get("/divisions/:id/recurring", s.listSchedules)
	app.Get("/recurring/:id", s.getSchedule)
	app.Post("/divisions/:id/recurring", s.createSchedule)
	app.Patch("/recurring/:id", s.editSchedule)
	app.Post("/recurring/:id/pause", s.pauseSchedule)
	app.Post("/recurring/:id/start", s.startSchedule)
	app.Post("/recurring/:id/stop", s.stopSchedule)
	app.Delete("/recurring/:id", s.deleteSchedule)

	// Last: whatever no route took.
	app.Use(func(c fiber.Ctx) error { return errNoRoute })
	return app
}

// checkStart refuses settings the server must not serve with.
func (s *server) checkStart() error {
	// With an empty key anyone could sign a link to any file.
	if s.cfg.mediaURLKey == "" {
		return errors.New("MEDIA_URL_KEY is empty: set it to a long random string, it signs the links to private files")
	}
	if s.drive == nil {
		return nil
	}
	return s.drive.checkRoot()
}

// main serves the API, and runs the recurring tasks' cron every 15 minutes.
// `seed` and `users` are the dev tools in seed.go and users.go; `run-due`
// runs the cron once.
func main() {
	if len(os.Args) > 1 && os.Args[1] == "users" {
		if err := usersCommand(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	// The contract check talks to a server over HTTP; it needs no database.
	if len(os.Args) > 1 && os.Args[1] == "contract" {
		if err := contractCommand(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	cfg := configFromEnv()
	db, err := openDB(cfg.db)
	if err != nil {
		log.Fatal(err)
	}
	if err := migrate(db); err != nil {
		log.Fatal(err)
	}
	srv := &server{db: db, cfg: cfg}
	if len(os.Args) > 1 {
		var err error
		switch os.Args[1] {
		case "seed":
			err = seedCommand(db, cfg.mediaDir, os.Args[2:])
		case "run-due":
			err = runDueCommand(srv)
		default:
			log.Fatalf("unknown command %q: seed, run-due, users, or none to serve", os.Args[1])
		}
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	if srv.drive, err = newDriveStore(cfg.driveCredentials, cfg.driveFolder); err != nil {
		log.Fatal(err)
	}
	if err := srv.checkStart(); err != nil {
		log.Fatal(err)
	}
	// The recurring tasks' cron (0024): the Worker's Cron Trigger ran it every 15 minutes.
	go srv.runEvery(15 * time.Minute)
	log.Fatal(newApp(srv).Listen(cfg.host + ":" + cfg.port))
}
