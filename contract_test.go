package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// The contract check's shape rules (v2-A43): keys must match both ways,
// types must be ones tasko-go sent, and only "null" accepts anything.
func TestContractShapes(t *testing.T) {
	parse := func(s string) any {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	// Two tasks, one with a description: the field becomes "null|string".
	want := shapeOf(parse(`[{"id":1,"description":null,"proof":null},{"id":2,"description":"x","proof":{"url":"u"}}]`))

	cases := []struct {
		got, err string
	}{
		{`[{"id":3,"description":"y","proof":{"url":"v"}}]`, ""},
		{`[{"id":3,"description":null,"proof":null}]`, ""},
		{`[]`, ""},
		{`[{"id":"3","description":null,"proof":null}]`, "x[0].id: want number, got string"},
		{`[{"id":3,"description":null}]`, "x[0].proof: missing"},
		{`[{"id":3,"description":null,"proof":null,"extra":1}]`, "x[0].extra: not in tasko-go's answer"},
		{`[{"id":3,"description":null,"proof":{"url":1}}]`, "x[0].proof.url: want string, got number"},
		{`{"id":3}`, "x: want an array, got an object"},
	}
	for _, c := range cases {
		err := checkShape("x", want, parse(c.got))
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != c.err {
			t.Errorf("%s: got %q, want %q", c.got, got, c.err)
		}
	}

	// A value tasko-go only ever sent as null is not checked.
	if err := checkShape("x", shapeOf(parse(`{"a":null}`)), parse(`{"a":[1]}`)); err != nil {
		t.Errorf("null accepts anything: %v", err)
	}
}

// The committed shapes are tasko-go's, so every step the run names has one.
func TestContractShapesFileCoversTheRun(t *testing.T) {
	var shapes map[string]any
	if err := json.Unmarshal(contractShapes, &shapes); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"login", "tabs", "task detail", "comment with files", "create schedule", "upload photo"} {
		if _, ok := shapes[name]; !ok {
			t.Errorf("contract_shapes.json has no %q", name)
		}
	}
	if user, _ := shapes["login"].(map[string]any)["user"].(map[string]any); user == nil || !strings.Contains(user["mustChangePassword"].(string), "bool") {
		t.Errorf("login.user.mustChangePassword should be a bool: %v", shapes["login"])
	}
}
