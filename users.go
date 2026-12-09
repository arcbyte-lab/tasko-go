package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

// The SQL that creates real users, with passwords hashed as login checks them:
//
//	go run . users users.json > users.sql
//	mysql ... < users.sql
//
// users.json: [{ "name": "Mira", "email": "mira@example.com", "password"?: "..." }]
// or, to also create divisions and who is in them (arcbyte decision 0010):
//
//	{ "divisions": [{ "prefix": "TECH", "name": "Tech" }],
//	  "users": [{ "name": "Mira", "email": "...", "divisions": { "TECH": "admin" } }] }
//
// Divisions and memberships are INSERT IGNORE, so listing one that exists is
// harmless. A user without a password gets a random one, printed to stderr to
// hand out. Everyone starts with must_change_password = 1. Keep users.json
// and users.sql out of git (both are ignored) and delete them once applied.

var divisionRoles = []string{"admin", "supervisor", "member", "viewer"}

type newUser struct {
	Name      string            `json:"name"`
	Email     string            `json:"email"`
	Password  string            `json:"password,omitempty"`
	Divisions map[string]string `json:"divisions,omitempty"`
}

type newDivision struct {
	Prefix string `json:"prefix"`
	Name   string `json:"name"`
}

type usersInput struct {
	Divisions []newDivision `json:"divisions"`
	Users     []newUser     `json:"users"`
}

func parseUsersInput(data []byte) (usersInput, error) {
	var in usersInput
	if trimmed := strings.TrimSpace(string(data)); strings.HasPrefix(trimmed, "[") {
		return in, json.Unmarshal(data, &in.Users)
	}
	return in, json.Unmarshal(data, &in)
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func randomPassword() string {
	b := make([]byte, 18)
	rand.Read(b)
	s := strings.NewReplacer("+", "", "/", "", "=", "").Replace(base64.StdEncoding.EncodeToString(b))
	return s[:16]
}

var spaces = regexp.MustCompile(`\s+`)

// usersSQL is the inserts for the divisions, the users and their
// memberships, and the passwords that were generated, by email.
func usersSQL(in usersInput) (statements []string, generated map[string]string, err error) {
	generated = map[string]string{}
	prefixes := map[string]bool{}
	for _, d := range in.Divisions {
		prefix, name := strings.TrimSpace(d.Prefix), strings.TrimSpace(d.Name)
		if prefix == "" || name == "" {
			b, _ := json.Marshal(d)
			return nil, nil, fmt.Errorf("Each division needs a prefix and a name: %s", b)
		}
		prefixes[prefix] = true
		slug := spaces.ReplaceAllString(strings.ToLower(name), "-")
		statements = append(statements, fmt.Sprintf(
			"INSERT IGNORE INTO divisions (prefix, name, slug, created_at, updated_at) VALUES (%s, %s, %s, UTC_TIMESTAMP(), UTC_TIMESTAMP());",
			quote(prefix), quote(name), quote(slug)))
	}
	var memberships []string
	for _, u := range in.Users {
		name, email := strings.TrimSpace(u.Name), strings.TrimSpace(u.Email)
		if name == "" || !strings.Contains(u.Email, "@") {
			b, _ := json.Marshal(u)
			return nil, nil, fmt.Errorf("Each user needs a name and an email: %s", b)
		}
		password := u.Password
		if password == "" {
			password = randomPassword()
			generated[email] = password
		}
		hash, err := hashPassword(password)
		if err != nil {
			return nil, nil, err
		}
		statements = append(statements, fmt.Sprintf(
			"INSERT INTO users (name, email, password, must_change_password, created_at, updated_at) VALUES (%s, %s, %s, 1, UTC_TIMESTAMP(), UTC_TIMESTAMP());",
			quote(name), quote(email), quote(hash)))
		for _, prefix := range sortedKeys(u.Divisions) {
			role := u.Divisions[prefix]
			if !prefixes[prefix] {
				return nil, nil, fmt.Errorf("%s: no division with prefix %s", u.Email, prefix)
			}
			if !slices.Contains(divisionRoles, role) {
				return nil, nil, fmt.Errorf("%s: role must be one of %s, not %s", u.Email, strings.Join(divisionRoles, ", "), role)
			}
			memberships = append(memberships, fmt.Sprintf(
				"INSERT IGNORE INTO division_members (user_id, division_id, role_type, created_at, updated_at) SELECT u.id, d.id, %s, UTC_TIMESTAMP(), UTC_TIMESTAMP() FROM users u, divisions d WHERE u.email = %s AND d.prefix = %s;",
				quote(role), quote(email), quote(prefix)))
		}
	}
	return append(statements, memberships...), generated, nil
}

func usersCommand(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: users users.json > users.sql")
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	in, err := parseUsersInput(data)
	if err != nil {
		return err
	}
	statements, generated, err := usersSQL(in)
	if err != nil {
		return err
	}
	fmt.Println(strings.Join(statements, "\n"))
	for _, email := range sortedKeys(generated) {
		fmt.Fprintf(os.Stderr, "%s\t%s\n", email, generated[email])
	}
	return nil
}
