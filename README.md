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
| `MEDIA_DIR` | `media` | where media files are kept |
| `MEDIA_URL_KEY` | empty | the secret that signs media links |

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

## Dates

MySQL keeps every date in UTC as `DATETIME` or `DATE`. The driver reads them
back as text, `YYYY-MM-DD HH:MM:SS` and `YYYY-MM-DD`: the strings D1 stored,
so the JSON does not change.
