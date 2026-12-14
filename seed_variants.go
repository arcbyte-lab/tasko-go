package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// --- variants.json → MySQL and the app's fixture -----------------------------
//
// Ported from tasko-cloudflare's scripts/variants-sql.ts (v2-A5), which
// documents the file. Slug ids become integers in file order; "days from
// today" become dates in the team's day.

type variants struct {
	root  *object
	kinds map[string][]*object
}

func parseVariants(data []byte) (*variants, error) {
	v, err := parseJSON(data)
	if err != nil {
		return nil, err
	}
	root, ok := v.(*object)
	if !ok {
		return nil, fmt.Errorf("variants.json: not an object")
	}
	out := &variants{root: root, kinds: map[string][]*object{}}
	for _, k := range root.keys {
		list, ok := root.get(k).([]any)
		if !ok {
			continue
		}
		for _, r := range list {
			out.kinds[k] = append(out.kinds[k], r.(*object))
		}
	}
	return out, nil
}

// variantPassword is Mira's hash in seed.sql: the password "password". Test data only.
const variantPassword = "pbkdf2_sha256$100000$aYcZ4HbhItQTTOEf14sASQ==$6YMHsCe+OdE3SEMDxafk9UPvpgBl6B4hkcKWIFgoEXA="

// variantRefs says which field points at which list.
var variantRefs = map[string]map[string]string{
	"divisionMembers":   {"user": "users", "division": "divisions"},
	"projects":          {"division": "divisions", "creator": "users"},
	"projectMembers":    {"user": "users", "project": "projects"},
	"tasks":             {"division": "divisions", "project": "projects", "creator": "users", "assignee": "users", "parent": "tasks", "recurring": "recurring"},
	"recurring":         {"division": "divisions", "creator": "users", "assignee": "users"},
	"personalTasks":     {"owner": "users"},
	"notifications":     {"user": "users", "actor": "users", "task": "tasks", "project": "projects"},
	"proofs":            {"task": "tasks", "user": "users"},
	"reviews":           {"task": "tasks", "reviewer": "users"},
	"extensionRequests": {"task": "tasks", "requester": "users"},
	"comments":          {"task": "tasks", "user": "users"},
	"reads":             {"user": "users", "task": "tasks"},
	"attachments":       {"task": "tasks", "user": "users", "comment": "comments"},
}

// Every table, children before parents.
var variantTables = []string{"notifications", "discussion_reads", "activity_logs", "task_deadline_requests", "attachments", "proofs", "comments", "task_reviews", "tasks", "recurring_tasks", "personal_tasks", "personal_access_tokens", "project_members", "projects", "division_members", "divisions", "users"}

type mediaObject struct{ key, sample string }

type variantsOut struct {
	statements []string
	fixture    *object
	objects    []mediaObject
}

// q is a SQL literal: null, a number, or a quoted string.
func q(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case json.Number:
		return t.String()
	case int:
		return strconv.Itoa(t)
	case string:
		return "'" + strings.ReplaceAll(t, "'", "''") + "'"
	case bool:
		return "'" + strconv.FormatBool(t) + "'"
	}
	panic(fmt.Sprintf("q: %T", v))
}

func or(v, fallback any) any {
	if v == nil {
		return fallback
	}
	return v
}

func num(v any) float64 {
	n, ok := v.(json.Number)
	if !ok {
		return 0
	}
	f, _ := n.Float64()
	return f
}

const sqlNow = "UTC_TIMESTAMP()"

// sqlDay is midnight of the team's day, n days from today, stored as UTC.
func sqlDay(n any) string {
	if n == nil {
		return "null"
	}
	return fmt.Sprintf("TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL %s DAY", n.(json.Number))
}

// sqlDate is the team's date n days from today.
func sqlDate(n any) string {
	if n == nil {
		return "null"
	}
	return fmt.Sprintf("DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR + INTERVAL %s DAY)", n.(json.Number))
}

func sqlAgo(n any) string {
	if n == nil {
		return sqlNow
	}
	return fmt.Sprintf("UTC_TIMESTAMP() - INTERVAL %s DAY", n.(json.Number))
}

func sqlHoursAgo(n any) string {
	return fmt.Sprintf("UTC_TIMESTAMP() - INTERVAL %s HOUR", q(or(n, 0)))
}

// sqlDayAt is sqlDay at a team wall-clock time, "HH:MM".
func sqlDayAt(n, at any) string {
	if n == nil || at == nil {
		return sqlDay(n)
	}
	h, m, _ := strings.Cut(at.(string), ":")
	hh, _ := strconv.Atoi(h)
	mm, _ := strconv.Atoi(m)
	return fmt.Sprintf("%s + INTERVAL %d HOUR + INTERVAL %d MINUTE", sqlDay(n), hh, mm)
}

// daysAgoAsDay is day(-n), for "completed n days ago".
func daysAgoAsDay(n any) string {
	if n == nil {
		return "null"
	}
	return sqlDay(json.Number(strconv.FormatFloat(-num(n), 'f', -1, 64)))
}

func variantsSQL(v *variants) (*variantsOut, error) {
	idOf := map[string]map[string]int{}
	for k, rows := range v.kinds {
		idOf[k] = map[string]int{}
		for i, r := range rows {
			idOf[k][r.str("id")] = i + 1
		}
	}
	var refErr error
	// refSlug is the integer id slug points at, through kind's field, or nil
	// when slug is unset.
	refSlug := func(kind, field string, slug any) any {
		if slug == nil {
			return nil
		}
		id, ok := idOf[variantRefs[kind][field]][slug.(string)]
		if !ok && refErr == nil {
			refErr = fmt.Errorf("%s: %s %q is not in variants.json", kind, field, slug)
		}
		return id
	}
	ref := func(kind, field string, r *object) any { return refSlug(kind, field, r.get(field)) }
	find := func(kind, slug string) *object {
		for _, r := range v.kinds[kind] {
			if r.str("id") == slug {
				return r
			}
		}
		return nil
	}

	// Codes: the division's prefix and a counter per division.
	counters := map[string]int{}
	codeOf := map[string]string{}
	for _, t := range v.kinds["tasks"] {
		prefix := find("divisions", t.str("division")).str("prefix")
		counters[prefix]++
		codeOf[t.str("id")] = fmt.Sprintf("%s-%04d", prefix, counters[prefix])
	}

	out := &variantsOut{}
	add := func(s string) { out.statements = append(out.statements, s) }

	add("SET FOREIGN_KEY_CHECKS = 0;")
	for _, t := range variantTables {
		add("DELETE FROM " + t + "; ALTER TABLE " + t + " AUTO_INCREMENT = 1;")
	}
	add("SET FOREIGN_KEY_CHECKS = 1;")
	// One commit for every insert below, not one each.
	add("START TRANSACTION;")

	for i, u := range v.kinds["users"] {
		mcp := 0
		if u.get("mustChangePassword") == true {
			mcp = 1
		}
		// A photo is a sample file, copied in as the user's avatar (v2-A10).
		var avatar any
		if sample := u.str("photo"); sample != "" {
			key := fmt.Sprintf("avatars/%d%s", i+1, filepath.Ext(sample))
			avatar = key
			out.objects = append(out.objects, mediaObject{key, sample})
		}
		add(fmt.Sprintf("insert into users (id, name, email, password, must_change_password, avatar, created_at, updated_at) values (%d, %s, %s, %s, %d, %s, %s, %s);",
			i+1, q(u.get("name")), q(u.get("email")), q(variantPassword), mcp, q(avatar), sqlNow, sqlNow))
	}
	for i, d := range v.kinds["divisions"] {
		add(fmt.Sprintf("insert into divisions (id, prefix, name, slug, created_at, updated_at) values (%d, %s, %s, %s, %s, %s);",
			i+1, q(d.get("prefix")), q(d.get("name")), q(d.get("name")), sqlNow, sqlNow))
	}
	for i, m := range v.kinds["divisionMembers"] {
		add(fmt.Sprintf("insert into division_members (id, user_id, division_id, role_type, created_at, updated_at) values (%d, %s, %s, %s, %s, %s);",
			i+1, q(ref("divisionMembers", "user", m)), q(ref("divisionMembers", "division", m)), q(m.get("role")), sqlAgo(m.get("joinedDaysAgo")), sqlNow))
	}
	for i, p := range v.kinds["projects"] {
		add(fmt.Sprintf("insert into projects (id, name, description, division_id, creator_id, status, due_date, created_at, updated_at) values (%d, %s, %s, %s, %s, %s, %s, %s, %s);",
			i+1, q(p.get("name")), q(p.get("description")), q(ref("projects", "division", p)), q(ref("projects", "creator", p)), q(p.get("status")), sqlDate(p.get("dueInDays")), sqlNow, sqlNow))
	}
	for i, m := range v.kinds["projectMembers"] {
		add(fmt.Sprintf("insert into project_members (id, project_id, user_id, role, created_at, updated_at) values (%d, %s, %s, %s, %s, %s);",
			i+1, q(ref("projectMembers", "project", m)), q(ref("projectMembers", "user", m)), q(m.get("role")), sqlNow, sqlNow))
	}
	scheduleOf := func(t *object) *object {
		if t.get("recurring") == nil {
			return nil
		}
		return find("recurring", t.str("recurring"))
	}
	for i, s := range v.kinds["recurring"] {
		var occ []*object
		for _, t := range v.kinds["tasks"] {
			if t.str("recurring") == s.str("id") {
				occ = append(occ, t)
			}
		}
		slices.SortStableFunc(occ, func(a, b *object) int { return cmpFloat(num(a.get("dueInDays")), num(b.get("dueInDays"))) })
		next := "null"
		if s.str("status") == "Active" {
			if len(occ) > 0 {
				next = sqlDayAt(occ[len(occ)-1].get("dueInDays"), s.get("dueTime"))
			} else {
				next = sqlDayAt(s.get("nextRunInDays"), s.get("dueTime"))
			}
		}
		last := "null"
		if len(occ) >= 2 {
			last = sqlDayAt(occ[len(occ)-2].get("dueInDays"), s.get("dueTime"))
		} else if len(occ) == 1 {
			last = sqlAgo(s.get("createdDaysAgo"))
		}
		every := or(s.get("every"), 1)
		weekdays := or(s.get("weekdays"), []any{})
		days := fmt.Sprintf(`{"every":%s,"weekdays":%s}`, compactJSON(every), compactJSON(weekdays))
		paused := "null"
		if s.get("pausedDaysAgo") != nil {
			paused = sqlAgo(s.get("pausedDaysAgo"))
		}
		add(fmt.Sprintf("insert into recurring_tasks (id, division_id, creator_id, assignee_id, name, description, priority_level, required_proof_type, frequency, schedule_days, due_time, status, paused_at, ends_on, ends_after, run_count, last_run_at, next_run_at, created_at, updated_at) values (%d, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %d, %s, %s, %s, %s);",
			i+1, q(ref("recurring", "division", s)), q(ref("recurring", "creator", s)), q(ref("recurring", "assignee", s)), q(s.get("name")), q(s.get("note")),
			q(or(s.get("priority"), 2)), q(s.get("proofRule")), q(s.get("frequency")), q(days), q(s.get("dueTime")), q(s.get("status")), paused,
			sqlDate(s.get("endsOnInDays")), q(s.get("endsAfter")), len(occ), last, next, sqlAgo(s.get("createdDaysAgo")), sqlNow))
	}
	for i, t := range v.kinds["tasks"] {
		var dueTime any
		if s := scheduleOf(t); s != nil {
			dueTime = s.get("dueTime")
		}
		review := "null"
		if t.str("status") == "review" {
			review = sqlNow
		}
		archived := "null"
		if t.get("archivedDaysAgo") != nil {
			archived = sqlAgo(t.get("archivedDaysAgo"))
		}
		add(fmt.Sprintf("insert into tasks (id, code, parent_id, division_id, project_id, creator_id, assignee_id, name, description, priority_level, status, due_date, completed_date, review_date, required_proof_type, cancelled_date, recurring_task_id, created_at, updated_at) values (%d, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s);",
			i+1, q(codeOf[t.str("id")]), q(ref("tasks", "parent", t)), q(ref("tasks", "division", t)), q(ref("tasks", "project", t)), q(ref("tasks", "creator", t)), q(ref("tasks", "assignee", t)),
			q(t.get("name")), q(t.get("description")), q(or(t.get("priority"), 2)), q(t.get("status")), sqlDayAt(t.get("dueInDays"), dueTime),
			daysAgoAsDay(t.get("completedDaysAgo")), review, q(t.get("proofRule")), archived, q(ref("tasks", "recurring", t)), sqlNow, sqlNow))
	}
	// A task in review was sent with its proof (0004): one by its assignee,
	// unless `proofs` lists its submissions.
	for i, t := range v.kinds["tasks"] {
		var sent []*object
		for _, p := range v.kinds["proofs"] {
			if p.str("task") == t.str("id") {
				sent = append(sent, p)
			}
		}
		if len(sent) == 0 {
			if t.str("status") != "review" || t.get("proofRule") == nil {
				continue
			}
			p := newObject()
			p.set("user", t.get("assignee"))
			p.set("hoursAgo", json.Number("1"))
			sent = []*object{p}
		}
		rule := t.str("proofRule")
		for n, p := range sent {
			var key any
			if rule != "link" {
				ext, sample := "pdf", "sample.pdf"
				if rule == "image" {
					ext, sample = "png", "sample-landscape.png"
				}
				k := fmt.Sprintf("proofs/%d/proof-%d.%s", i+1, n+1, ext)
				out.objects = append(out.objects, mediaObject{k, sample})
				key = k
			}
			file := or(key, fmt.Sprintf("https://example.com/proof/%d/%d", i+1, n+1))
			kind := or(t.get("proofRule"), "link")
			user := q(refSlug("tasks", "assignee", p.get("user")))
			add(fmt.Sprintf("insert into proofs (task_id, user_id, file, kind, file_key, created_at, updated_at) values (%d, %s, %s, %s, %s, %s, %s);",
				i+1, user, q(file), q(kind), q(key), sqlHoursAgo(p.get("hoursAgo")), sqlHoursAgo(p.get("hoursAgo"))))
		}
	}
	for _, r := range v.kinds["reviews"] {
		add(fmt.Sprintf("insert into task_reviews (task_id, reviewer_id, decision, reason, created_at, updated_at) values (%s, %s, %s, %s, %s, %s);",
			q(ref("reviews", "task", r)), q(ref("reviews", "reviewer", r)), q(r.get("decision")), q(r.get("reason")), sqlHoursAgo(r.get("hoursAgo")), sqlHoursAgo(r.get("hoursAgo"))))
	}
	for _, x := range v.kinds["extensionRequests"] {
		t := find("tasks", x.str("task"))
		add(fmt.Sprintf("insert into task_deadline_requests (task_id, requester_id, current_due_date, requested_due_date, reason, status, created_at, updated_at) values (%s, %s, %s, %s, %s, 'pending', %s, %s);",
			q(ref("extensionRequests", "task", x)), q(ref("extensionRequests", "requester", x)), sqlDay(t.get("dueInDays")), sqlDay(x.get("dueInDays")), q(x.get("reason")), sqlHoursAgo(x.get("hoursAgo")), sqlHoursAgo(x.get("hoursAgo"))))
	}
	// Oldest first, so ids follow time as they do live: /discussions orders by id.
	comments := slices.Clone(v.kinds["comments"])
	slices.SortStableFunc(comments, func(a, b *object) int { return cmpFloat(num(b.get("hoursAgo")), num(a.get("hoursAgo"))) })
	commentID := map[string]any{}
	for i, m := range comments {
		commentID[m.str("id")] = i + 1
		add(fmt.Sprintf("insert into comments (id, task_id, user_id, comment, created_at, updated_at) values (%d, %s, %s, %s, %s, %s);",
			i+1, q(ref("comments", "task", m)), q(ref("comments", "user", m)), q(m.get("body")), sqlHoursAgo(m.get("hoursAgo")), sqlHoursAgo(m.get("hoursAgo"))))
	}
	for i, a := range v.kinds["attachments"] {
		task := ref("attachments", "task", a)
		key := fmt.Sprintf("attachments/%v/%d-%s", task, i+1, a.str("name"))
		out.objects = append(out.objects, mediaObject{key, a.str("sample")})
		add(fmt.Sprintf("insert into attachments (id, task_id, user_id, comment_id, file, original_name, size, mime, width, height, created_at, updated_at) values (%d, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s);",
			i+1, q(task), q(ref("attachments", "user", a)), q(commentID[a.str("comment")]), q(key), q(a.get("name")), q(a.get("size")), q(a.get("mime")), q(a.get("width")), q(a.get("height")), sqlHoursAgo(a.get("hoursAgo")), sqlHoursAgo(a.get("hoursAgo"))))
	}
	for _, x := range v.kinds["reads"] {
		add(fmt.Sprintf("insert into discussion_reads (user_id, task_id, last_read_at) values (%s, %s, %s);",
			q(ref("reads", "user", x)), q(ref("reads", "task", x)), sqlHoursAgo(x.get("hoursAgo"))))
	}
	// Mira's bell (0038): `data` as notify() writes it, so GET /notifications
	// words it and finds its target. Their ids are the slugs, in SQL and export.
	for _, n := range v.kinds["notifications"] {
		data := newObject()
		data.set("actorId", ref("notifications", "actor", n))
		if n.get("task") != nil {
			data.set("taskId", ref("notifications", "task", n))
			data.set("taskName", find("tasks", n.str("task")).get("name"))
		}
		if n.has("approved") {
			data.set("approved", n.get("approved"))
		}
		if n.get("project") != nil {
			data.set("projectId", ref("notifications", "project", n))
			data.set("projectName", find("projects", n.str("project")).get("name"))
		}
		at := sqlHoursAgo(n.get("hoursAgo"))
		read := "null"
		if n.get("read") == true {
			read = at
		}
		add(fmt.Sprintf("insert into notifications (id, type, notifiable_type, notifiable_id, data, read_at, created_at, updated_at) values (%s, %s, 'user', %s, %s, %s, %s, %s);",
			q(n.get("id")), q(n.get("type")), q(ref("notifications", "user", n)), q(compactJSON(data)), read, at, at))
	}
	for i, t := range v.kinds["personalTasks"] {
		add(fmt.Sprintf("insert into personal_tasks (id, user_id, title, note, status, priority_level, due_date, completed_at, created_at, updated_at) values (%d, %s, %s, %s, %s, %s, %s, %s, %s, %s);",
			i+1, q(ref("personalTasks", "owner", t)), q(t.get("title")), q(t.get("note")), q(t.get("status")), q(or(t.get("priority"), 2)),
			sqlDay(t.get("dueInDays")), daysAgoAsDay(t.get("completedDaysAgo")), sqlNow, sqlNow))
	}

	add("COMMIT;")

	// The same cases with integer ids; `slug` keeps the readable name for tests.
	out.fixture = newObject()
	out.fixture.set("about", v.root.get("about"))
	for _, kind := range v.root.keys {
		rows, ok := v.kinds[kind]
		if !ok {
			if _, isList := v.root.get(kind).([]any); isList {
				out.fixture.set(kind, []any{})
			}
			continue
		}
		list := make([]any, len(rows))
		for i, r := range rows {
			o := newObject()
			for _, k := range r.keys {
				o.set(k, r.get(k))
			}
			// A notification's id is a string in the table, so it keeps its slug.
			if kind != "notifications" {
				o.set("id", i+1)
			}
			o.set("slug", r.get("id"))
			for _, field := range sortedKeys(variantRefs[kind]) {
				if r.get(field) != nil {
					o.set(field, ref(kind, field, r))
				}
			}
			if kind == "tasks" {
				o.set("code", codeOf[r.str("id")])
			}
			list[i] = o
		}
		out.fixture.set(kind, list)
	}
	if refErr != nil {
		return nil, refErr
	}
	return out, nil
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// compactJSON is JSON.stringify(v) with no spaces.
func compactJSON(v any) string {
	switch t := v.(type) {
	case []any:
		parts := make([]string, len(t))
		for i, x := range t {
			parts[i] = compactJSON(x)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case *object:
		parts := make([]string, len(t.keys))
		for i, k := range t.keys {
			parts[i] = jsString(k) + ":" + compactJSON(t.vals[k])
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	return jsJSON(v, "")
}
