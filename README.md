# tasko-go

The Tasko v2 API in Go: Fiber v3 and MySQL 8. It was ported from
[tasko-cloudflare](https://github.com/arcbyte-lab/tasko-cloudflare) (Hono, D1),
now frozen for reference, and answers the same routes with the same JSON, so the app only changes
`API_URL`. The plan and its tickets (v2-A26 to A34):
[arcbyte `ideas/tasko/hacker/tasko-go-migration-plan.md`](https://github.com/arcbyte-lab/arcbyte/blob/main/ideas/tasko/hacker/tasko-go-migration-plan.md).

## Run it locally

Settings come from the environment, or from a `.env` file in this folder
(never committed; a variable already set wins over `.env`):

| Variable | Default | What |
|---|---|---|
| `SERVER_HOST` | all interfaces | the address to listen on |
| `SERVER_PORT` | `9000` | the port |
| `DB_HOST`, `DB_PORT` | `localhost`, `3306` | MySQL |
| `DB_NAME` | `tasko_db` | the database |
| `DB_USER`, `DB_PASSWORD` | `root`, empty | the MySQL login |
| `TEST_DB_NAME` | `DB_NAME` + `_test` | the database the tests wipe |
| `MEDIA_DIR` | `media` | where media files are kept; with Google Drive, a cache for the uploads that are there (profile photos, seeded files and older uploads are only here) |
| `MEDIA_URL_KEY` | none, required to serve | the secret that signs media links: any long random string, such as `openssl rand -hex 32` |
| `GOOGLE_DRIVE_CREDENTIALS` | empty | path to a service account's JSON key (never committed) |
| `GOOGLE_DRIVE_FOLDER_ID` | empty | the Shared Drive, or a folder in it, that keeps uploads; the service account must be its Content manager |

Leave both `GOOGLE_DRIVE_*` empty to keep files on disk only. With one of them, a key file that can't be read, or a folder the service account can't find, the server does not start. If Google can't be reached at startup, it logs that and starts.

Create the two databases once:

```sql
CREATE DATABASE tasko_db;
CREATE DATABASE tasko_db_test;
```

Then `go run .`. It applies any new `migrations/*.sql` on start. The server
sets the MySQL session to UTC and reads dates as text itself.

With the app on the Android emulator: `adb reverse tcp:9000 tcp:9000` and
`--dart-define=API_URL=http://localhost:9000`.

## Seed data

Both commands empty every table first.

```sh
go run . seed                         # seed/seed.sql, cases.sql, calendar.sql
go run . seed variants                # seed/variants.json, and its sample media into MEDIA_DIR
go run . seed variants ../tasko-flutter   # also writes the app's fixtures/variants.json
```

`seed variants` also rewrites `seed/variants.sql`, the SQL it ran. Every
seeded user's password is "password". "Today" is the team's day (UTC+7),
stored as UTC.

Real users: `go run . users users.json > users.sql` (see `users.go` for the
format), then run `users.sql` in MySQL. Passwords it makes up go to stderr.
`users.json` and `users.sql` are ignored by git; delete them once applied.

## Test

```sh
go test ./...
```

The tests drop every table in `TEST_DB_NAME`, migrate it, and empty it
before each test. They refuse to run if it is the server's own database.

## Contract check

`go run . contract` sends the v2 app's requests (F1 to F8) to a running
server and checks each status code and the shape of each JSON answer
against `contract_shapes.json`. tasko-go is the reference; tasko-app's
`/api/v2` must pass the same run, so the app can use either one.

```sh
# tasko-go, seeded: Ana is an admin of division 1, Mira a member
go run . contract -base http://127.0.0.1:9000 -lead ana@arcbyte.dev:password -member mira@arcbyte.dev:password -division 1

# tasko-app: logins are NIKs
go run . contract -base https://<tasko-app>/api/v2 -lead <nik>:<password> -member <nik>:<password> -division <id>
```

It stops at the first difference and names the step, the route and the key.
It makes its own data, named `contract-<time>`, and cancels the projects it
made; the member's name and password are put back, their photo is replaced
and their notifications end up read. Run it on seed or test data, not on
real people.

When tasko-go's answers change on purpose, record the shapes again from a
fresh seed (a member who already has a photo would record `avatar` as never
null), and review the diff of `contract_shapes.json` like code:

```sh
go run . seed
go run . contract -base http://127.0.0.1:9000 -lead ana@arcbyte.dev:password -member mira@arcbyte.dev:password -division 1 -record contract_shapes.json
```

A value tasko-go only sent as `null` in that run is not checked.

## Where things are

One Go package, `main`. No file is longer than 600 lines; when one grows past
that, split it by concern. Every route is registered in `newApp` in `main.go`.

**Server and auth**

| File | What it holds |
|---|---|
| `main.go` | config from env and `.env`, opening MySQL, migrations, the error handler, the route table, `main` |
| `auth.go` | login, logout, the bearer-token middleware, `/me`, change password, user search |
| `password.go` | PBKDF2 password hashing, the same format tasko-cloudflare uses |
| `avatar.go` | profile photo upload and its signed links |

**Tabs and tasks**

| File | What it holds |
|---|---|
| `tabs.go` | `/tabs`: private, divisions, projects; a tab's tasks and members |
| `tasks.go` | request body helpers (`body`, `readBody`), due dates, task codes |
| `taskroutes.go` | what the `task_*.go` handlers share: status rules, loading and guarding a task, inserts, `SET` clauses, logs, reviewers |
| `task_fields.go` | `fields`: reading the editable task fields from a body |
| `task_edit.go` | create, edit and archive a task, team and personal |
| `task_status.go` | status moves (the checkbox rules) |
| `task_subtasks.go` | subtasks, team and personal |
| `task_detail.go` | `GET /tasks/:id` and Task Detail |
| `comments.go` | adding a comment, with or without files |
| `task_review.go` | reviews, deadline requests |
| `proofs.go` | proof upload (image or file) that sends a task to review |

**Projects**

| File | What it holds |
|---|---|
| `projects.go` | roles and their checks; create, get, edit, cancel and reopen a project |
| `project_clone.go` | Duplicate (`/projects/:id/clone`) |
| `project_members.go` | add a member, change a role, remove or leave |

**Recurring tasks**

| File | What it holds |
|---|---|
| `recurring.go` | the repeat rules (next due date, slots), loading a schedule, the cron (`runDue`, `runEvery`) |
| `recurring_routes.go` | the `/recurring` and `/divisions/:id/recurring` handlers and reading their bodies |

**Activity, notifications, discussions, media**

| File | What it holds |
|---|---|
| `activity.go` | writing activity log rows, and who may open which log |
| `discussions.go` | the Discussion list, and the `/activity` log pages |
| `notifications.go` | `notify`, and the bell routes |
| `media.go` | media folders, a task's files, signed file links |
| `drive.go` | saving, opening and removing uploaded files: Google Drive, with `MEDIA_DIR` in front |
| `files.go` | what an uploaded file may be, and shrinking images (proofs, discussion files) |

**Data and tools**

| File | What it holds |
|---|---|
| `seed.go` | `go run . seed`: emptying tables, running the seed SQL |
| `seed_json.go` | JSON that keeps key order, written as `JSON.stringify` writes it |
| `seed_variants.go` | `variants.json` to SQL and to the app's fixture |
| `users.go` | `go run . users`: SQL for real users |
| `contract.go`, `contract_shapes.json` | `go run . contract`: the v2 app's requests against any server, and tasko-go's answer shapes |
| `migrations/` | the schema, applied in order on start |
| `seed/` | the seed SQL, `variants.json`, and sample media |

**Tests.** Each `foo_test.go` tests `foo.go`. `main_test.go` sets up the test
database and holds the shared helpers (`resetDB`, `login`, `call`). There are
a few exceptions:

| Test file | What it tests |
|---|---|
| `taskroutes_test.go` | task create and edit over HTTP, plus helpers the `task_*_test.go` files use |
| `task_activity_test.go`, `task_notify_test.go` | the log rows and notifications that task changes write |
| `media_test.go` | discussions and media |
| `logs_test.go` | the `/activity` log pages (in `discussions.go`) |
| `notifications_test.go` | the bell and `notify` |
| `tabs_test.go` | tabs, and the activity writer |
| `recurring_cron_test.go` | `runDue` |
| `seed_variants_test.go` | `variants.json` and the SQL made from it |

## Dates

MySQL keeps every date in UTC as `DATETIME` or `DATE`. The driver reads them
back as text, `YYYY-MM-DD HH:MM:SS` and `YYYY-MM-DD`: the strings D1 stored,
so the JSON does not change.
