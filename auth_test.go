package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Ported from tasko-cloudflare: auth.test.ts, password.test.ts,
// profile.test.ts and users.test.ts, plus the login checks moved here from
// cases.test.ts and users-sql.test.ts.

const miraJSON = `{"id":1,"name":"Mira","email":"mira@arcbyte.dev","avatar":null,"mustChangePassword":false}`

func mustExec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := testDB.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func loginAs(t *testing.T, email, password string) (int, string) {
	t.Helper()
	return call(t, "POST", "/auth/login", "", map[string]string{"email": email, "password": password})
}

// --- login ---

func TestLoginReturnsATokenAndTheUserAndStoresOnlyItsHash(t *testing.T) {
	resetDB(t)
	status, body := loginAs(t, "mira@arcbyte.dev", "password")
	if status != 200 {
		t.Fatalf("login = %d %s", status, body)
	}
	var out struct {
		Token string          `json:"token"`
		User  json.RawMessage `json:"user"`
	}
	json.Unmarshal([]byte(body), &out)
	if string(out.User) != miraJSON {
		t.Errorf("user = %s, want %s", out.User, miraJSON)
	}
	var kind, stored string
	var id, days int
	if err := testDB.QueryRow("SELECT tokenable_type, tokenable_id, token, ROUND(TIMESTAMPDIFF(SECOND, UTC_TIMESTAMP(), expires_at) / 86400) FROM personal_access_tokens").
		Scan(&kind, &id, &stored, &days); err != nil {
		t.Fatal(err)
	}
	if kind != "user" || id != 1 || days != 30 {
		t.Errorf("token row = %s %d, %d days", kind, id, days)
	}
	if stored == out.Token || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(stored) {
		t.Errorf("stored %q for token %q: want its SHA-256", stored, out.Token)
	}
}

func TestLoginAnswersAWrongPasswordAndAnUnknownEmailTheSame(t *testing.T) {
	resetDB(t)
	s1, wrong := loginAs(t, "mira@arcbyte.dev", "nope")
	s2, unknown := loginAs(t, "nobody@arcbyte.dev", "password")
	if s1 != 401 || s2 != 401 || wrong != unknown {
		t.Errorf("wrong = %d %q, unknown = %d %q", s1, wrong, s2, unknown)
	}
}

func TestLoginMatchesTheEmailInAnyCase(t *testing.T) {
	resetDB(t)
	if status, _ := loginAs(t, "Mira@Arcbyte.dev", "password"); status != 200 {
		t.Errorf("status = %d", status)
	}
}

func TestLoginAnswersANullBodyWith400(t *testing.T) {
	resetDB(t)
	for _, body := range []any{json.RawMessage("null"), json.RawMessage("[1]"), map[string]any{"email": "mira@arcbyte.dev", "password": 1}} {
		if status, _ := call(t, "POST", "/auth/login", "", body); status != 400 {
			t.Errorf("%v = %d, want 400", body, status)
		}
	}
	if status, _ := call(t, "POST", "/auth/login", "", nil); status != 400 {
		t.Errorf("no body = %d, want 400", status)
	}
}

func TestLoginAnswersAMalformedStoredHashWith401(t *testing.T) {
	resetDB(t)
	for _, bad := range []string{"pbkdf2_sha256$100000$AAAA$AAAA", "pbkdf2_sha256$999999$AAAA$AAAA", "pbkdf2_sha256$100000"} {
		mustExec(t, "UPDATE users SET password = ? WHERE id = 1", bad)
		if status, _ := loginAs(t, "mira@arcbyte.dev", "password"); status != 401 {
			t.Errorf("%s: status = %d, want 401", bad, status)
		}
	}
}

func TestLoginRejectsAnInactiveUser(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE users SET is_active = 0 WHERE id = 1")
	if status, _ := loginAs(t, "mira@arcbyte.dev", "password"); status != 401 {
		t.Errorf("status = %d", status)
	}
}

func TestLoginReportsMustChangePasswordAtLoginAndOnMe(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE users SET must_change_password = 1 WHERE id = 1")
	_, body := loginAs(t, "mira@arcbyte.dev", "password")
	if !strings.Contains(body, `"mustChangePassword":true`) {
		t.Errorf("login = %s", body)
	}
	_, me := call(t, "GET", "/me", login(t, "mira@arcbyte.dev"), nil)
	if !strings.Contains(me, `"mustChangePassword":true`) {
		t.Errorf("/me = %s", me)
	}
}

// The special logins of cases.sql (cases.test.ts).
func TestLoginSpecialCases(t *testing.T) {
	resetDB(t)
	conn, err := testDB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := execSeed(t.Context(), conn, "cases.sql"); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if _, body := loginAs(t, "gita@arcbyte.dev", "password"); !strings.Contains(body, `"mustChangePassword":true`) {
		t.Errorf("Gita = %s, must change her password", body)
	}
	if status, _ := loginAs(t, "hadi@arcbyte.dev", "password"); status != 401 {
		t.Errorf("Hadi, inactive = %d, want 401", status)
	}
}

// The users tool makes users who can log in (users-sql.test.ts).
func TestUsersToolUsersCanLogIn(t *testing.T) {
	resetDB(t)
	statements, generated, err := usersSQL(usersInput{Users: []newUser{
		{Name: "Gita O'Brien", Email: "gita@example.com", Password: "s3cret!"},
		{Name: "Hadi", Email: "hadi@example.com"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	execAll(t, strings.Join(statements, "\n"))
	status, body := loginAs(t, "gita@example.com", "s3cret!")
	if status != 200 || !strings.Contains(body, `"name":"Gita O'Brien"`) || !strings.Contains(body, `"mustChangePassword":true`) {
		t.Errorf("Gita = %d %s", status, body)
	}
	if status, _ := loginAs(t, "hadi@example.com", generated["hadi@example.com"]); status != 200 {
		t.Errorf("Hadi with the generated password = %d", status)
	}
}

// --- the token ---

func TestMeReturnsTheViewerAndMarksTheTokenUsed(t *testing.T) {
	resetDB(t)
	status, body := call(t, "GET", "/me", login(t, "mira@arcbyte.dev"), nil)
	if status != 200 || body != miraJSON {
		t.Errorf("/me = %d %s", status, body)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM personal_access_tokens WHERE last_used_at IS NOT NULL"); n != 1 {
		t.Error("last_used_at is not set")
	}
}

func TestMeWritesLastUsedAtAtMostOnceAnHour(t *testing.T) {
	resetDB(t)
	token := login(t, "mira@arcbyte.dev")
	usedAt := func() string { return one[string](t, "SELECT last_used_at FROM personal_access_tokens") }
	mustExec(t, "UPDATE personal_access_tokens SET last_used_at = UTC_TIMESTAMP() - INTERVAL 10 MINUTE")
	recent := usedAt()
	call(t, "GET", "/me", token, nil)
	if usedAt() != recent {
		t.Error("written again within the hour")
	}
	mustExec(t, "UPDATE personal_access_tokens SET last_used_at = UTC_TIMESTAMP() - INTERVAL 2 HOUR")
	old := usedAt()
	call(t, "GET", "/me", token, nil)
	if usedAt() == old {
		t.Error("not written after an hour")
	}
}

// Hono's bearerAuth answers, header included.
func TestTokenAnswersAsHonosBearerAuth(t *testing.T) {
	resetDB(t)
	for _, c := range []struct {
		header, challenge, body string
		status                  int
	}{
		{"", `Bearer realm=""`, "Unauthorized", 401},
		{"Bearer not-a-token", `Bearer error="invalid_token"`, "Unauthorized", 401},
		{"Bearer ", `Bearer error="invalid_request"`, "Bad Request", 400},
		{"Basic abc", `Bearer error="invalid_request"`, "Bad Request", 400},
		{"Bearer a b", `Bearer error="invalid_request"`, "Bad Request", 400},
	} {
		req := httptest.NewRequest("GET", "/me", nil)
		if c.header != "" {
			req.Header.Set("Authorization", c.header)
		}
		res, err := testApp.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 64)
		n, _ := res.Body.Read(b)
		if res.StatusCode != c.status || string(b[:n]) != c.body || res.Header.Get("WWW-Authenticate") != c.challenge {
			t.Errorf("%q = %d %q %q, want %d %q %q", c.header, res.StatusCode, b[:n], res.Header.Get("WWW-Authenticate"), c.status, c.body, c.challenge)
		}
	}
	// The scheme in any case, as Hono reads it.
	token := login(t, "mira@arcbyte.dev")
	req := httptest.NewRequest("GET", "/me", nil)
	req.Header.Set("Authorization", "bearer "+token)
	if res, _ := testApp.Test(req); res.StatusCode != 200 {
		t.Errorf("lower-case scheme = %d", res.StatusCode)
	}
}

func TestTokenRejectsAnExpiredOne(t *testing.T) {
	resetDB(t)
	token := login(t, "mira@arcbyte.dev")
	mustExec(t, "UPDATE personal_access_tokens SET expires_at = UTC_TIMESTAMP() - INTERVAL 1 MINUTE")
	if status, _ := call(t, "GET", "/me", token, nil); status != 401 {
		t.Errorf("status = %d", status)
	}
}

func TestTokenOfAUserMadeInactiveAfterLogin(t *testing.T) {
	resetDB(t)
	token := login(t, "mira@arcbyte.dev")
	mustExec(t, "UPDATE users SET is_active = 0 WHERE id = 1")
	if status, _ := call(t, "GET", "/me", token, nil); status != 401 {
		t.Errorf("status = %d", status)
	}
}

func TestLogoutDeletesTheToken(t *testing.T) {
	resetDB(t)
	token := login(t, "mira@arcbyte.dev")
	if status, _ := call(t, "POST", "/auth/logout", token, map[string]any{}); status != 204 {
		t.Errorf("logout = %d", status)
	}
	if status, _ := call(t, "GET", "/me", token, nil); status != 401 {
		t.Errorf("/me after logout = %d", status)
	}
	if n := one[int](t, "SELECT COUNT(*) FROM personal_access_tokens"); n != 0 {
		t.Errorf("%d tokens left", n)
	}
}

// --- password (password.test.ts) ---

func miraTokens(t *testing.T) int {
	return one[int](t, "SELECT COUNT(*) FROM personal_access_tokens WHERE tokenable_id = 1")
}

func changePassword(t *testing.T, token string, body any) int {
	t.Helper()
	status, _ := call(t, "POST", "/me/password", token, body)
	return status
}

func TestAvatarComesWithLoginAndMeNullWhenUnset(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE users SET avatar = 'avatars/mira.png' WHERE id = 1")
	_, body := loginAs(t, "mira@arcbyte.dev", "password")
	// Sent as a signed link to the file, not its key (v2-A10).
	if !strings.Contains(body, `"avatar":"http://example.com/media/files/avatar-1?exp=`) {
		t.Errorf("login = %s", body)
	}
	if _, me := call(t, "GET", "/me", login(t, "mira@arcbyte.dev"), nil); !strings.Contains(me, `"avatar":"http://example.com/media/files/avatar-1?exp=`) {
		t.Errorf("Mira's /me = %s", me)
	}
	if _, me := call(t, "GET", "/me", login(t, "ana@arcbyte.dev"), nil); !strings.Contains(me, `"avatar":null`) {
		t.Errorf("Ana's /me = %s", me)
	}
}

func TestPasswordRefusesAWrongCurrentOneAndChangesNothing(t *testing.T) {
	resetDB(t)
	if s := changePassword(t, login(t, "mira@arcbyte.dev"), map[string]string{"current": "wrong-one", "new": "new-password"}); s != 401 {
		t.Errorf("status = %d", s)
	}
	if s, _ := loginAs(t, "mira@arcbyte.dev", "password"); s != 200 {
		t.Error("the password changed")
	}
}

func TestPasswordRefusesAShortUnchangedOrMissingNewOne(t *testing.T) {
	resetDB(t)
	token := login(t, "mira@arcbyte.dev")
	for _, body := range []map[string]string{
		{"current": "password", "new": "short"},
		{"current": "password", "new": "password"},
		{"current": "password"},
	} {
		if s := changePassword(t, token, body); s != 400 {
			t.Errorf("%v = %d, want 400", body, s)
		}
	}
}

func TestPasswordSetsTheNewOneKeepsThisLoginAndSignsOutTheOthers(t *testing.T) {
	resetDB(t)
	other := login(t, "mira@arcbyte.dev")
	token := login(t, "mira@arcbyte.dev")
	if n := miraTokens(t); n != 2 {
		t.Fatalf("%d tokens", n)
	}
	if s := changePassword(t, token, map[string]string{"current": "password", "new": "new-password"}); s != 204 {
		t.Fatalf("change = %d", s)
	}
	if s, _ := loginAs(t, "mira@arcbyte.dev", "password"); s != 401 {
		t.Error("the old password still works")
	}
	if s, _ := loginAs(t, "mira@arcbyte.dev", "new-password"); s != 200 {
		t.Error("the new password does not work")
	}
	if s, _ := call(t, "GET", "/me", token, nil); s != 200 {
		t.Error("this login ended")
	}
	if s, _ := call(t, "GET", "/me", other, nil); s != 401 {
		t.Error("the other login still works")
	}
}

func TestMustChangePasswordBlocksAllButMeThePasswordChangeAndLogout(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE users SET must_change_password = 1 WHERE id = 1")
	token := login(t, "mira@arcbyte.dev")
	status, body := call(t, "GET", "/tabs", token, nil)
	if status != 403 || body != `{"error":"password_change_required"}` {
		t.Errorf("/tabs = %d %s", status, body)
	}
	if s, _ := call(t, "PATCH", "/me", token, map[string]string{"name": "M"}); s != 403 {
		t.Errorf("PATCH /me = %d, want 403", s)
	}
	if s, _ := call(t, "GET", "/me", token, nil); s != 200 {
		t.Errorf("/me = %d", s)
	}
	if s := changePassword(t, token, map[string]string{"current": "password", "new": "new-password"}); s != 204 {
		t.Fatalf("change = %d", s)
	}
	if s, _ := call(t, "GET", "/tabs", token, nil); s != 200 {
		t.Errorf("/tabs after the change = %d", s)
	}
	if _, me := call(t, "GET", "/me", token, nil); !strings.Contains(me, `"mustChangePassword":false`) {
		t.Errorf("/me = %s", me)
	}
}

func TestMustChangePasswordStillLetsTheUserLogOut(t *testing.T) {
	resetDB(t)
	mustExec(t, "UPDATE users SET must_change_password = 1 WHERE id = 1")
	if s, _ := call(t, "POST", "/auth/logout", login(t, "mira@arcbyte.dev"), nil); s != 204 {
		t.Errorf("logout = %d", s)
	}
}

// --- PATCH /me (profile.test.ts) ---

func patchMe(t *testing.T, token string, body any) (int, map[string]any) {
	t.Helper()
	status, raw := call(t, "PATCH", "/me", token, body)
	var out map[string]any
	json.Unmarshal([]byte(raw), &out)
	return status, out
}

func TestPatchMeChangesTheNameAloneTrimmedAndKeepsEveryLogin(t *testing.T) {
	resetDB(t)
	other := login(t, "mira@arcbyte.dev")
	token := login(t, "mira@arcbyte.dev")
	status, out := patchMe(t, token, map[string]string{"name": "  Mira Lestari "})
	if status != 200 || out["id"] != 1.0 || out["name"] != "Mira Lestari" || out["email"] != "mira@arcbyte.dev" {
		t.Errorf("= %d %v", status, out)
	}
	if n := miraTokens(t); n != 2 {
		t.Errorf("%d tokens, want 2", n)
	}
	if _, me := call(t, "GET", "/me", other, nil); !strings.Contains(me, `"name":"Mira Lestari"`) {
		t.Errorf("the other login's /me = %s", me)
	}
}

func TestPatchMeChangesTheEmailAndEndsEveryLogin(t *testing.T) {
	resetDB(t)
	other := login(t, "mira@arcbyte.dev")
	token := login(t, "mira@arcbyte.dev")
	status, out := patchMe(t, token, map[string]string{"email": "mira.l@arcbyte.dev"})
	if status != 200 || out["name"] != "Mira" || out["email"] != "mira.l@arcbyte.dev" {
		t.Errorf("= %d %v", status, out)
	}
	if n := miraTokens(t); n != 0 {
		t.Errorf("%d tokens, want 0", n)
	}
	for _, tok := range []string{token, other} {
		if s, _ := call(t, "GET", "/me", tok, nil); s != 401 {
			t.Errorf("a login survived: %d", s)
		}
	}
	login(t, "mira.l@arcbyte.dev")
}

func TestPatchMeChangesBothAtOnce(t *testing.T) {
	resetDB(t)
	_, out := patchMe(t, login(t, "mira@arcbyte.dev"), map[string]string{"name": "M", "email": "m@arcbyte.dev"})
	if out["name"] != "M" || out["email"] != "m@arcbyte.dev" {
		t.Errorf("= %v", out)
	}
}

func TestPatchMeRefusesAnEmptyNameOrABadEmailAndChangesNothing(t *testing.T) {
	resetDB(t)
	token := login(t, "mira@arcbyte.dev")
	for _, body := range []any{map[string]any{"name": "   "}, map[string]any{"name": 42}, map[string]any{"name": nil}, map[string]any{"email": "not-an-email"}} {
		if s, _ := patchMe(t, token, body); s != 400 {
			t.Errorf("%v = %d, want 400", body, s)
		}
	}
	if _, me := call(t, "GET", "/me", token, nil); me != miraJSON {
		t.Errorf("/me = %s", me)
	}
}

func TestPatchMeRefusesSomeoneElsesEmailInAnyCase(t *testing.T) {
	resetDB(t)
	token := login(t, "mira@arcbyte.dev")
	status, raw := call(t, "PATCH", "/me", token, map[string]string{"email": "ANA@arcbyte.dev"})
	if status != 409 || raw != "That email is already in use" {
		t.Errorf("= %d %q", status, raw)
	}
	if s, _ := call(t, "GET", "/me", token, nil); s != 200 {
		t.Error("signed out")
	}
}

func TestPatchMeTakesTheSameEmailInAnotherCaseAsNoChange(t *testing.T) {
	resetDB(t)
	token := login(t, "mira@arcbyte.dev")
	if s, _ := patchMe(t, token, map[string]string{"email": "Mira@Arcbyte.dev"}); s != 200 {
		t.Errorf("= %d", s)
	}
	if s, _ := call(t, "GET", "/me", token, nil); s != 200 {
		t.Error("signed out")
	}
}

func TestPatchMeIgnoresAnyOtherField(t *testing.T) {
	resetDB(t)
	_, out := patchMe(t, login(t, "mira@arcbyte.dev"), map[string]any{"name": "Mira", "mustChangePassword": true, "id": 9})
	if out["id"] != 1.0 || out["mustChangePassword"] != false {
		t.Errorf("= %v", out)
	}
}

// --- GET /users (users.test.ts) ---

func searchUsers(t *testing.T, token, q string) []userRef {
	t.Helper()
	path := "/users"
	if q != "-" {
		path += "?q=" + strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(q, "%", "%25"), "@", "%40"), " ", "%20")
	}
	status, body := call(t, "GET", path, token, nil)
	if status != 200 {
		t.Fatalf("%s = %d %s", path, status, body)
	}
	var out []userRef
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestUsersFindsActiveUsersByNameOrEmailAnyCase(t *testing.T) {
	resetDB(t)
	mira := login(t, "mira@arcbyte.dev")
	if got := searchUsers(t, mira, "BUDI"); fmt.Sprint(got) != fmt.Sprint([]userRef{{3, "Budi", "budi@arcbyte.dev"}}) {
		t.Errorf("BUDI = %v", got)
	}
	if got := searchUsers(t, mira, "@arcbyte.dev"); len(got) < 2 {
		t.Errorf("@arcbyte.dev = %v", got)
	}
	if _, body := call(t, "GET", "/users?q=nobody", mira, nil); body != "[]" {
		t.Errorf("nobody = %s, want []", body)
	}
}

func TestUsersLeavesOutInactiveUsers(t *testing.T) {
	resetDB(t)
	mira := login(t, "mira@arcbyte.dev")
	mustExec(t, "UPDATE users SET is_active = 0 WHERE id = 3")
	if got := searchUsers(t, mira, "budi"); len(got) != 0 {
		t.Errorf("= %v", got)
	}
}

func TestUsersTreatsPercentAndUnderscoreAsPlainText(t *testing.T) {
	resetDB(t)
	mira := login(t, "mira@arcbyte.dev")
	for _, q := range []string{"%", "_", "!"} {
		if got := searchUsers(t, mira, q); len(got) != 0 {
			t.Errorf("%q = %v", q, got)
		}
	}
}

func TestUsersReturnsAtMost20ByNameWhenQIsEmpty(t *testing.T) {
	resetDB(t)
	mira := login(t, "mira@arcbyte.dev")
	for i := range 25 {
		mustExec(t, "INSERT INTO users (name, email, password) VALUES (?, ?, 'x')", fmt.Sprintf("Zed %02d", i), fmt.Sprintf("zed%d@example.com", i))
	}
	// A lower-case name sorts after every capital, as in D1.
	mustExec(t, "INSERT INTO users (name, email, password) VALUES ('aaron', 'aaron@example.com', 'x')")
	all := searchUsers(t, mira, "-")
	names := make([]string, len(all))
	for i, u := range all {
		names[i] = u.Name
	}
	if len(all) != 20 || !slices.IsSorted(names) || slices.Contains(names, "aaron") {
		t.Errorf("= %v", names)
	}
	if got := searchUsers(t, mira, "zed"); len(got) != 20 {
		t.Errorf("zed = %d", len(got))
	}
}

func TestUsersNeedsALogin(t *testing.T) {
	resetDB(t)
	if s, _ := call(t, "GET", "/users", "nope", nil); s != 401 {
		t.Errorf("= %d", s)
	}
}
