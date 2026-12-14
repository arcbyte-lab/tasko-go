package main

// v2-A10: the profile photo, PUT /me/avatar, and its link on user payloads.

import (
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// pngBytes starts as a PNG, then isn't one.
var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 64)...)

func putAvatar(t *testing.T, token string, body []byte) (int, string) {
	t.Helper()
	req := httptest.NewRequest("PUT", "/me/avatar", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := testApp.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func avatarFiles(t *testing.T) []string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(testMediaDir, "avatars", "*"))
	return files
}

func clearAvatars(t *testing.T) {
	os.RemoveAll(filepath.Join(testMediaDir, "avatars"))
	t.Cleanup(func() { os.RemoveAll(filepath.Join(testMediaDir, "avatars")) })
}

// openBody follows a signed link and answers its status, type and body.
func openBody(t *testing.T, link string) (int, string, []byte) {
	t.Helper()
	res := open(t, link)
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header.Get("Content-Type"), b
}

func TestAvatarUploadAJPGOrPNGAndItsLinkServesIt(t *testing.T) {
	resetDB(t)
	clearAvatars(t)
	mira := asUser(t, "mira")
	for _, tc := range []struct {
		name string
		body []byte
	}{{"a PNG", pngOf(t, twoHalves(40, 80, red, blue))}, {"a phone's photo", phonePhoto(t, twoHalves(80, 40, red, blue), 6)}} {
		s, raw := putAvatar(t, mira, tc.body)
		u := decode[user](t, raw)
		if s != 200 || u.ID != 1 || u.Avatar == nil || !strings.Contains(*u.Avatar, "/media/files/avatar-1?exp=") {
			t.Fatalf("put %s = %d %s", tc.name, s, raw)
		}
		status, mime, body := openBody(t, *u.Avatar)
		if status != 200 || mime != "image/jpeg" {
			t.Fatalf("open %s = %d %s %d bytes", tc.name, status, mime, len(body))
		}
		// Kept upright, with no EXIF and so no GPS position (v2-A40).
		if b := decoded(t, body).Bounds(); b.Dx() != 40 || b.Dy() != 80 {
			t.Errorf("%s is kept %v", tc.name, b)
		}
		if bytes.Contains(body, []byte("GPS")) || bytes.Contains(body, []byte("Exif")) {
			t.Errorf("%s keeps its EXIF", tc.name)
		}
	}
	// The second upload replaced the first: one file left.
	if files := avatarFiles(t); len(files) != 1 || filepath.Ext(files[0]) != ".jpg" {
		t.Errorf("files = %v", files)
	}
	if key := one[string](t, "SELECT avatar FROM users WHERE id = 1"); !strings.HasPrefix(key, "avatars/1-") {
		t.Errorf("users.avatar = %q", key)
	}
}

func TestAvatarRefusesOtherTypesAndBigFiles(t *testing.T) {
	resetDB(t)
	clearAvatars(t)
	mira := asUser(t, "mira")
	for _, tc := range []struct {
		name   string
		body   []byte
		status int
	}{
		{"text", []byte("hello, not a photo"), 415},
		{"empty", nil, 415},
		{"a GIF", []byte("GIF89a......"), 415},
		{"a broken image", pngBytes, 415},
		{"over 5 MB", append(append([]byte{}, pngBytes...), make([]byte, avatarMaxBytes)...), 413},
	} {
		if s, raw := putAvatar(t, mira, tc.body); s != tc.status {
			t.Errorf("%s = %d %s", tc.name, s, raw)
		}
	}
	if files := avatarFiles(t); len(files) != 0 {
		t.Errorf("files = %v", files)
	}
	if one[bool](t, "SELECT avatar IS NOT NULL FROM users WHERE id = 1") {
		t.Error("users.avatar was set")
	}
}

func TestAvatarABrokenPhotoLeavesTheOldOne(t *testing.T) {
	resetDB(t)
	clearAvatars(t)
	mira := asUser(t, "mira")
	putAvatar(t, mira, pngOf(t, twoHalves(8, 8, red, blue)))
	before := avatarFiles(t)
	if s, raw := putAvatar(t, mira, pngBytes); s != 415 {
		t.Errorf("= %d %s", s, raw)
	}
	if files := avatarFiles(t); len(before) != 1 || len(files) != 1 || files[0] != before[0] {
		t.Errorf("files = %v, were %v", files, before)
	}
	if s, _, _ := openBody(t, *getJSON[user](t, mira, "/me").Avatar); s != 200 {
		t.Errorf("the old photo = %d", s)
	}
}

func TestAvatarLinkFailsTamperedExpiredOrWithoutAPhoto(t *testing.T) {
	resetDB(t)
	clearAvatars(t)
	_, raw := putAvatar(t, asUser(t, "mira"), pngOf(t, twoHalves(8, 8, red, blue)))
	link := *decode[user](t, raw).Avatar
	expired := signedURL("test-media-key", "http://x", "avatar-1", time.Now().Add(-2*linkSeconds*time.Second))
	noPhoto := signedURL("test-media-key", "http://x", "avatar-3", time.Now())
	for name, tc := range map[string]struct {
		link   string
		status int
	}{
		"tampered":   {strings.Replace(link, "avatar-1", "avatar-3", 1), 403},
		"expired":    {expired, 403},
		"no photo":   {noPhoto, 404},
		"no user":    {signedURL("test-media-key", "http://x", "avatar-999", time.Now()), 404},
		"the signed": {link, 200},
	} {
		if s, _, _ := openBody(t, tc.link); s != tc.status {
			t.Errorf("%s = %d", name, s)
		}
	}
}

func TestAvatarEveryUserPayloadCarriesTheLinkOrNull(t *testing.T) {
	resetDB(t)
	clearAvatars(t)
	mira, ana, budi := asUser(t, "mira"), asUser(t, "ana"), asUser(t, "budi")
	putAvatar(t, mira, pngOf(t, twoHalves(8, 8, red, blue)))
	isLink := func(p *string) bool { return p != nil && strings.Contains(*p, "/media/files/avatar-1?") }
	check := func(what string, ok bool) {
		t.Helper()
		if !ok {
			t.Errorf("%s: no link", what)
		}
	}

	check("/me", isLink(getJSON[user](t, mira, "/me").Avatar))
	_, raw := call(t, "POST", "/auth/login", "", map[string]string{"email": "mira@arcbyte.dev", "password": "password"})
	check("login", isLink(decode[struct{ User user }](t, raw).User.Avatar))
	if getJSON[user](t, budi, "/me").Avatar != nil {
		t.Error("/me: Budi has no photo, but a link")
	}

	members := getJSON[[]member](t, budi, "/tabs/division/1/members")
	for _, mb := range members {
		if (mb.User.ID == 1) != isLink(mb.User.Avatar) || (mb.User.ID != 1 && mb.User.Avatar != nil) {
			t.Errorf("members: %+v", mb.User)
		}
	}

	// Mira assigns a task to herself and comments; she assigns Budi one.
	_, raw = send(t, mira, "POST", "/tabs/project/1/tasks", m{"name": "Mine", "priority": 2, "assigneeId": 1})
	mine := decode[task](t, raw).ID
	_, raw = send(t, mira, "POST", "/tasks/"+strconv.FormatInt(mine, 10)+"/comments", m{"body": "On it"})
	check("new comment's author", isLink(decode[commentOut](t, raw).Author.Avatar))
	d := getJSON[detailOut](t, budi, "/tasks/"+strconv.FormatInt(mine, 10)+"/detail")
	check("detail assignee", d.Assignee != nil && isLink(d.Assignee.Avatar))
	check("detail comment author", len(d.Comments) == 1 && isLink(d.Comments[0].Author.Avatar))
	discussions := getJSON[struct{ Discussions []discussion }](t, budi, "/discussions").Discussions
	check("discussion's last author", len(discussions) > 0 && discussions[0].TaskID == mine && isLink(discussions[0].Last.Author.Avatar))

	send(t, mira, "POST", "/tabs/project/1/tasks", m{"name": "Yours", "priority": 2, "assigneeId": 3})
	n := bell(t, budi)[0]
	check("notification actor", n.Actor != nil && n.Actor.ID == 1 && isLink(n.Actor.Avatar))

	s := createSchedule(t, ana, standup(m{"assigneeId": 1}))
	check("schedule assignee", s.Assignee != nil && isLink(s.Assignee.Avatar))
	if b := createSchedule(t, ana, standup(nil)); b.Assignee == nil || b.Assignee.Avatar != nil {
		t.Errorf("schedule for Budi: %+v", b.Assignee)
	}
}
