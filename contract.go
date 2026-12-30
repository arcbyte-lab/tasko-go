package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	imagepng "image/png"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
)

// The contract check (v2-A43): `go run . contract` sends the v2 app's
// requests, in F-order, to any server that claims tasko-go's API, and checks
// each answer's status code and the shape of its JSON (keys and value types,
// not values). tasko-go is the reference: the expected shapes are recorded
// from it with -record into contract_shapes.json, which is reviewed and
// committed like code. Record only on a fresh `go run . seed`: a shape is
// what the run saw, so a member who already has a photo records "avatar" as
// never null. tasko-app's /api/v2 must pass the same run.
//
// It makes its own data, named "contract-<time>", and needs only a division
// where -lead is an admin and -member a member. The member's name and
// password are put back; their photo is replaced and their notifications end
// up read. The projects it makes are cancelled at the end.

//go:embed contract_shapes.json
var contractShapes []byte

type multipartBody struct {
	fields map[string]string
	files  map[string][]byte // name → bytes, all sent as "files[]", as the app does
}

// contractFailure stops the run at the first difference.
type contractFailure struct{ msg string }

type contract struct {
	base      string
	client    *http.Client
	want      map[string]any // step name → expected shape
	seen      map[string]any // with -record: the shapes tasko-go answered
	recording bool
	names     map[string]bool
}

func contractCommand(args []string) (err error) {
	flags := flag.NewFlagSet("contract", flag.ContinueOnError)
	base := flags.String("base", "http://127.0.0.1:9000", "the API's base URL, e.g. https://tasko.example/api/v2")
	lead := flags.String("lead", "", "login:password of an admin of -division")
	member := flags.String("member", "", "login:password of a member of -division")
	division := flags.Int64("division", 0, "a division where -lead is an admin and -member a member")
	record := flags.String("record", "", "write the shapes this server answers to this file instead of checking them (tasko-go only)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	leadLogin, leadPassword, ok1 := strings.Cut(*lead, ":")
	memberLogin, memberPassword, ok2 := strings.Cut(*member, ":")
	if !ok1 || !ok2 || *division == 0 {
		return errors.New("usage: contract -base URL -lead login:password -member login:password -division ID [-record file]")
	}
	c := &contract{
		base:      strings.TrimRight(*base, "/"),
		client:    &http.Client{Timeout: 60 * time.Second},
		seen:      map[string]any{},
		recording: *record != "",
		names:     map[string]bool{},
	}
	if err := json.Unmarshal(contractShapes, &c.want); err != nil {
		return fmt.Errorf("contract_shapes.json: %w", err)
	}
	defer func() {
		if r := recover(); r != nil {
			f, ok := r.(contractFailure)
			if !ok {
				panic(r)
			}
			err = errors.New(f.msg)
		}
	}()
	c.run(leadLogin, leadPassword, memberLogin, memberPassword, *division)
	if c.recording {
		out, err := json.MarshalIndent(c.seen, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(*record, append(out, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Printf("recorded %d shapes into %s\n", len(c.seen), *record)
		return nil
	}
	fmt.Println("contract: all steps match")
	return nil
}

// run is the app's use of the API, F1 to F8. Each call names its step; the
// name keys its shape.
func (c *contract) run(leadLogin, leadPassword, memberLogin, memberPassword string, division int64) {
	tag := "contract-" + time.Now().UTC().Format("20060102-150405")
	day := func(days int) string { return time.Now().UTC().AddDate(0, 0, days).Format("2006-01-02") }
	instant := func(days int) string {
		return time.Now().UTC().AddDate(0, 0, days).Truncate(time.Hour).Format("2006-01-02T15:04:05.000Z")
	}
	photo := contractPNG()
	div := fmt.Sprint(division)

	// F1: login, the viewer, Home.
	c.call("health", "", "GET", "/", nil, 200)
	c.call("no token", "", "GET", "/me", nil, 401)
	lead := c.call("login", "", "POST", "/auth/login", map[string]any{"email": leadLogin, "password": leadPassword}, 200)
	leadToken := jsonStr(lead, "token")
	mem := c.call("login member", "", "POST", "/auth/login", map[string]any{"email": memberLogin, "password": memberPassword}, 200)
	memberToken := jsonStr(mem, "token")
	memberID := jsonNum(jsonGet(mem, "user"), "id")
	memberName := jsonStr(jsonGet(mem, "user"), "name")
	c.call("me", leadToken, "GET", "/me", nil, 200)
	c.call("unknown path", leadToken, "GET", "/"+tag, nil, 404)
	c.call("tabs", leadToken, "GET", "/tabs", nil, 200)
	c.call("division tasks", leadToken, "GET", "/tabs/division/"+div+"/tasks", nil, 200)
	c.call("division members", leadToken, "GET", "/tabs/division/"+div+"/members", nil, 200)

	// F3: a project with the member in it.
	c.call("search users", leadToken, "GET", "/users?q="+strings.ReplaceAll(memberName, " ", "%20"), nil, 200)
	project := c.call("create project", leadToken, "POST", "/projects", map[string]any{
		"divisionId": division, "name": tag, "description": "Made by the contract check.", "dueDate": day(30),
		"members": []any{map[string]any{"userId": memberID, "role": "member"}},
	}, 201)
	p := fmt.Sprint(jsonNum(project, "id"))
	c.call("project", leadToken, "GET", "/projects/"+p, nil, 200)
	c.call("edit project", leadToken, "PATCH", "/projects/"+p, map[string]any{"description": "Edited by the contract check."}, 200)
	c.call("set member role", leadToken, "PATCH", "/projects/"+p+"/members/"+fmt.Sprint(memberID), map[string]any{"role": "viewer"}, 200)
	c.call("remove member", leadToken, "DELETE", "/projects/"+p+"/members/"+fmt.Sprint(memberID), nil, 204)
	c.call("add member", leadToken, "POST", "/projects/"+p+"/members", map[string]any{"userId": memberID, "role": "member"}, 201)
	c.call("project members", leadToken, "GET", "/tabs/project/"+p+"/members", nil, 200)

	// F4, F5: tasks, sub-tasks, status, proofs, review.
	newTask := func(name, proof string) string {
		t := c.call("create task", leadToken, "POST", "/tabs/project/"+p+"/tasks", map[string]any{
			"name": name, "description": "Made by the contract check.", "priority": 2, "dueDate": instant(7),
			"assigneeId": memberID, "proofRule": proof,
		}, 201)
		return fmt.Sprint(jsonNum(t, "id"))
	}
	t1 := newTask(tag+" link", "link")
	c.call("task", leadToken, "GET", "/tasks/"+t1, nil, 200)
	c.call("edit task", leadToken, "PATCH", "/tasks/"+t1, map[string]any{
		"name": tag + " link", "description": "Edited.", "priority": 3, "dueDate": instant(8),
		"assigneeId": memberID, "proofRule": "link",
	}, 200)
	sub := c.call("add sub-task", leadToken, "POST", "/tasks/"+t1+"/subtasks", map[string]any{"name": "First step"}, 201)
	s1 := fmt.Sprint(jsonNum(sub, "id"))
	c.call("edit sub-task", leadToken, "PATCH", "/tasks/"+t1+"/subtasks/"+s1, map[string]any{"name": "First step, edited"}, 200)
	extra := c.call("add sub-task", leadToken, "POST", "/tasks/"+t1+"/subtasks", map[string]any{"name": "Dropped step"}, 201)
	c.call("delete sub-task", leadToken, "DELETE", "/tasks/"+t1+"/subtasks/"+fmt.Sprint(jsonNum(extra, "id")), nil, 204)
	c.call("start task", memberToken, "PATCH", "/tasks/"+t1+"/status", map[string]any{"status": "inProgress"}, 200)
	c.call("finish sub-task", memberToken, "PATCH", "/tasks/"+s1+"/status", map[string]any{"status": "done"}, 200)
	c.call("submit link", memberToken, "PATCH", "/tasks/"+t1+"/status", map[string]any{"status": "review", "proofUrl": "https://example.com/" + tag}, 200)
	c.call("task detail", leadToken, "GET", "/tasks/"+t1+"/detail", nil, 200)
	c.call("decline", leadToken, "POST", "/tasks/"+t1+"/reviews", map[string]any{"approve": false, "reason": "Contract check: try again."}, 200)
	c.call("submit link", memberToken, "PATCH", "/tasks/"+t1+"/status", map[string]any{"status": "review", "proofUrl": "https://example.com/" + tag + "/2"}, 200)
	c.call("approve", leadToken, "POST", "/tasks/"+t1+"/reviews", map[string]any{"approve": true}, 200)

	t2 := newTask(tag+" image", "image")
	c.call("start task", memberToken, "PATCH", "/tasks/"+t2+"/status", map[string]any{"status": "inProgress"}, 200)
	c.call("upload proof", memberToken, "POST", "/tasks/"+t2+"/proof?name=contract.png", photo, 200)

	t3 := newTask(tag+" archived", "link")
	c.call("request deadline", memberToken, "POST", "/tasks/"+t3+"/deadline-requests", map[string]any{"newDue": instant(14), "reason": "Contract check."}, 204)
	c.call("archive task", leadToken, "POST", "/tasks/"+t3+"/archive", map[string]any{}, 204)

	personal := c.call("create personal task", memberToken, "POST", "/tabs/private/0/tasks", map[string]any{
		"name": tag + " personal", "description": nil, "priority": 2, "dueDate": instant(3),
	}, 201)
	pt := fmt.Sprint(jsonNum(personal, "id"))
	c.call("edit personal task", memberToken, "PATCH", "/personal-tasks/"+pt, map[string]any{
		"name": tag + " personal", "description": "Edited.", "priority": 1, "dueDate": instant(4),
	}, 200)
	psub := c.call("add personal sub-task", memberToken, "POST", "/personal-tasks/"+pt+"/subtasks", map[string]any{"name": "Step"}, 201)
	ps := fmt.Sprint(jsonNum(psub, "id"))
	c.call("edit personal sub-task", memberToken, "PATCH", "/personal-tasks/"+pt+"/subtasks/"+ps, map[string]any{"name": "Step, edited"}, 200)
	c.call("delete personal sub-task", memberToken, "DELETE", "/personal-tasks/"+pt+"/subtasks/"+ps, nil, 204)
	c.call("start personal task", memberToken, "PATCH", "/personal-tasks/"+pt+"/status", map[string]any{"status": "inProgress"}, 200)
	c.call("personal task detail", memberToken, "GET", "/personal-tasks/"+pt+"/detail", nil, 200)
	c.call("private tasks", memberToken, "GET", "/tabs/private/0/tasks", nil, 200)

	// F6, F7: comments, Discussion, Media.
	c.call("comment", memberToken, "POST", "/tasks/"+t1+"/comments", map[string]any{"body": "Contract check comment."}, 201)
	c.call("comment with files", memberToken, "POST", "/tasks/"+t1+"/comments",
		multipartBody{fields: map[string]string{"body": "With a photo."}, files: map[string][]byte{"contract.png": photo}}, 201)
	c.call("discussions", leadToken, "GET", "/discussions?q="+tag, nil, 200)
	c.call("read discussion", leadToken, "POST", "/discussions/"+t1+"/read", map[string]any{}, 204)
	c.call("media folders", leadToken, "GET", "/media/folders", nil, 200)
	c.call("media folder", leadToken, "GET", "/media/folders/project/"+p, nil, 200)
	files := c.call("media files", leadToken, "GET", "/media/tasks/"+t2+"/files", nil, 200)
	if list, _ := jsonGet(files, "files").([]any); len(list) > 0 {
		c.fetch("signed file", jsonStr(list[0], "url"), 200)
	} else {
		c.fail("media files: the uploaded proof is not listed")
	}
	notes := c.call("notifications", memberToken, "GET", "/notifications", nil, 200)
	if list, _ := notes.([]any); len(list) > 0 {
		c.call("read notification", memberToken, "POST", "/notifications/"+jsonStr(list[0], "id")+"/read", nil, 204)
	} else {
		c.fail("notifications: the member got none from the steps above")
	}
	c.call("read all notifications", memberToken, "POST", "/notifications/read-all", nil, 204)

	// F8: a schedule, from creation to deletion; members only read.
	rule := map[string]any{"frequency": "weekly", "every": 1, "weekdays": []int{1, 4}, "dueTime": "09:00", "endsOn": nil, "endsAfter": nil}
	schedule := map[string]any{"name": tag + " weekly", "note": "Contract check.", "priority": 2, "proofRule": nil, "assigneeId": memberID, "rule": rule}
	created := c.call("create schedule", leadToken, "POST", "/divisions/"+div+"/recurring", schedule, 201)
	r := fmt.Sprint(jsonNum(created, "id"))
	c.call("schedules", leadToken, "GET", "/divisions/"+div+"/recurring", nil, 200)
	c.call("schedule", leadToken, "GET", "/recurring/"+r, nil, 200)
	schedule["note"] = "Edited."
	c.call("edit schedule", leadToken, "PATCH", "/recurring/"+r, schedule, 200)
	c.call("pause schedule", leadToken, "POST", "/recurring/"+r+"/pause", nil, 200)
	c.call("start schedule", leadToken, "POST", "/recurring/"+r+"/start", nil, 200)
	c.call("schedules as member", memberToken, "GET", "/divisions/"+div+"/recurring", nil, 200)
	c.call("create schedule as member", memberToken, "POST", "/divisions/"+div+"/recurring", schedule, 403)
	c.call("stop schedule", leadToken, "POST", "/recurring/"+r+"/stop", nil, 200)
	c.call("delete schedule", leadToken, "DELETE", "/recurring/"+r, nil, 204)

	// F3 again: clone, then cancel both projects so they leave the tabs.
	clone := c.call("clone project", leadToken, "POST", "/projects/"+p+"/clone", map[string]any{"name": tag + " copy", "copy": "tasks"}, 201)
	c.call("cancel project", leadToken, "POST", "/projects/"+fmt.Sprint(jsonNum(clone, "id"))+"/cancel", nil, 200)
	c.call("cancel project", leadToken, "POST", "/projects/"+p+"/cancel", nil, 200)

	// F2: the member's profile, photo and password, each put back.
	c.call("rename", memberToken, "PATCH", "/me", map[string]any{"name": memberName + " " + tag}, 200)
	c.call("rename", memberToken, "PATCH", "/me", map[string]any{"name": memberName}, 200)
	c.call("upload photo", memberToken, "PUT", "/me/avatar", photo, 200)
	changed := memberPassword + "-contract"
	c.call("change password", memberToken, "POST", "/me/password", map[string]any{"current": memberPassword, "new": changed}, 204)
	again := c.call("login member", "", "POST", "/auth/login", map[string]any{"email": memberLogin, "password": changed}, 200)
	againToken := jsonStr(again, "token")
	c.call("change password", againToken, "POST", "/me/password", map[string]any{"current": changed, "new": memberPassword}, 204)
	last := c.call("login member", "", "POST", "/auth/login", map[string]any{"email": memberLogin, "password": memberPassword}, 200)
	lastToken := jsonStr(last, "token")
	c.call("logout", lastToken, "POST", "/auth/logout", nil, 204)
	c.call("logged out", lastToken, "GET", "/me", nil, 401)
	c.call("logout", leadToken, "POST", "/auth/logout", nil, 204)
}

func (c *contract) fail(format string, args ...any) {
	panic(contractFailure{fmt.Sprintf(format, args...)})
}

// call sends one request and checks its status, then its JSON's shape
// against the step's recorded one (or records it). It returns the JSON.
func (c *contract) call(name, token, method, path string, body any, status int) any {
	var reader io.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
	case []byte:
		reader, contentType = bytes.NewReader(b), "application/octet-stream"
	case multipartBody:
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		for k, v := range b.fields {
			w.WriteField(k, v)
		}
		for fileName, data := range b.files {
			part, _ := w.CreateFormFile("files[]", fileName)
			part.Write(data)
		}
		w.Close()
		reader, contentType = &buf, w.FormDataContentType()
	default:
		raw, _ := json.Marshal(b)
		reader, contentType = bytes.NewReader(raw), "application/json"
	}
	req, err := http.NewRequest(method, c.base+path, reader)
	if err != nil {
		c.fail("%s: %v", name, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return c.check(name, method+" "+path, req, status)
}

// fetch is a GET with no token, for signed links that are absolute URLs.
func (c *contract) fetch(name, url string, status int) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		c.fail("%s: %v", name, err)
	}
	c.check(name, "GET "+url, req, status)
}

func (c *contract) check(name, route string, req *http.Request, status int) any {
	res, err := c.client.Do(req)
	if err != nil {
		c.fail("%s (%s): %v", name, route, err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != status {
		c.fail("%s (%s): status %d, want %d: %.200s", name, route, res.StatusCode, status, strings.Join(strings.Fields(string(raw)), " "))
	}
	var got any
	isJSON := strings.HasPrefix(res.Header.Get("Content-Type"), "application/json")
	if isJSON {
		if err := json.Unmarshal(raw, &got); err != nil {
			c.fail("%s (%s): bad JSON: %v", name, route, err)
		}
	}
	// A name used twice (e.g. "create task") is one shape, checked each time.
	if isJSON && status < 300 {
		if c.recording {
			c.seen[name] = mergeShapes(c.seen[name], shapeOf(got), c.names[name])
		} else if want, ok := c.want[name]; !ok {
			c.fail("%s (%s): no recorded shape; record it from tasko-go with -record", name, route)
		} else if err := checkShape(name, want, got); err != nil {
			c.fail("%s (%s): %v", name, route, err)
		}
	}
	c.names[name] = true
	fmt.Printf("ok  %-28s %s\n", name, route)
	return got
}

// shapeOf turns a JSON value into its shape: "string", "number", "bool" or
// "null"; an object of shapes; an array of one shape, the merge of its
// elements, or empty when it had none. An object that may be null carries
// "?": true. Types that vary are joined with "|", e.g. "string|null".
func shapeOf(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[k] = shapeOf(e)
		}
		return out
	case []any:
		var elem any
		for i, e := range x {
			elem = mergeShapes(elem, shapeOf(e), i > 0)
		}
		if elem == nil {
			return []any{}
		}
		return []any{elem}
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "bool"
	default:
		return "null"
	}
}

func mergeShapes(a, b any, haveA bool) any {
	if !haveA || a == nil {
		return b
	}
	am, aMap := a.(map[string]any)
	bm, bMap := b.(map[string]any)
	switch {
	case aMap && bMap:
		out := map[string]any{}
		for k, v := range am {
			out[k] = v
		}
		for k, v := range bm {
			if old, ok := out[k]; ok {
				out[k] = mergeShapes(old, v, true)
			} else {
				out[k] = v
			}
		}
		return out
	case aMap && b == "null":
		am["?"] = true
		return am
	case bMap && a == "null":
		bm["?"] = true
		return bm
	}
	al, aList := a.([]any)
	bl, bList := b.([]any)
	if aList && bList {
		switch {
		case len(al) == 0:
			return bl
		case len(bl) == 0:
			return al
		}
		return []any{mergeShapes(al[0], bl[0], true)}
	}
	as, aStr := a.(string)
	bs, bStr := b.(string)
	if aStr && bStr {
		types := strings.Split(as, "|")
		for _, t := range strings.Split(bs, "|") {
			if !slices.Contains(types, t) {
				types = append(types, t)
			}
		}
		sort.Strings(types)
		return strings.Join(types, "|")
	}
	return b // an object or array against a scalar: the later answer wins
}

// checkShape says where got differs from want. Only "null" accepts any
// value: tasko-go sent nothing there to compare with.
func checkShape(path string, want, got any) error {
	switch w := want.(type) {
	case string:
		if w == "null" {
			return nil
		}
		g, ok := shapeOf(got).(string)
		if !ok || !slices.Contains(strings.Split(w, "|"), g) {
			return fmt.Errorf("%s: want %s, got %s", path, w, describe(got))
		}
	case map[string]any:
		if got == nil && w["?"] == true {
			return nil
		}
		g, ok := got.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: want an object, got %s", path, describe(got))
		}
		for k := range g {
			if _, ok := w[k]; !ok {
				return fmt.Errorf("%s.%s: not in tasko-go's answer", path, k)
			}
		}
		for k, sub := range w {
			if k == "?" {
				continue
			}
			v, ok := g[k]
			if !ok {
				return fmt.Errorf("%s.%s: missing", path, k)
			}
			if err := checkShape(path+"."+k, sub, v); err != nil {
				return err
			}
		}
	case []any:
		g, ok := got.([]any)
		if !ok {
			return fmt.Errorf("%s: want an array, got %s", path, describe(got))
		}
		if len(w) == 0 {
			return nil
		}
		for i, e := range g {
			if err := checkShape(fmt.Sprintf("%s[%d]", path, i), w[0], e); err != nil {
				return err
			}
		}
	}
	return nil
}

func describe(v any) string {
	switch v.(type) {
	case map[string]any:
		return "an object"
	case []any:
		return "an array"
	}
	return shapeOf(v).(string)
}

func jsonGet(v any, key string) any {
	m, _ := v.(map[string]any)
	return m[key]
}

func jsonStr(v any, key string) string {
	s, ok := jsonGet(v, key).(string)
	if !ok {
		panic(contractFailure{fmt.Sprintf("the answer has no string %q", key)})
	}
	return s
}

func jsonNum(v any, key string) int64 {
	n, ok := jsonGet(v, key).(float64)
	if !ok {
		panic(contractFailure{fmt.Sprintf("the answer has no number %q", key)})
	}
	return int64(n)
}

// contractPNG is a small photo for the uploads: 64×64, one colour.
func contractPNG() []byte {
	img := image.NewGray(image.Rect(0, 0, 64, 64))
	for i := range img.Pix {
		img.Pix[i] = 0x80
	}
	var buf bytes.Buffer
	imagepng.Encode(&buf, img)
	return buf.Bytes()
}
