package main

import (
	"fmt"
	"testing"
)

// Request helpers shared by the task tests. The tests themselves are in
// task_*_test.go.

func send(t *testing.T, token, method, path string, b any) (int, string) {
	t.Helper()
	return call(t, method, path, token, b)
}

func status(t *testing.T, token, method, path string, b any) int {
	t.Helper()
	s, _ := call(t, method, path, token, b)
	return s
}

type m = map[string]any

func taskOut(t *testing.T, raw string) map[string]any { return decode[map[string]any](t, raw) }

// matches is toMatchObject: every key in want is in got, equal.
func matches(t *testing.T, got map[string]any, want m) {
	t.Helper()
	for k, v := range want {
		gv := got[k]
		if n, ok := v.(int); ok {
			v = float64(n)
		}
		if fmt.Sprint(gv) != fmt.Sprint(v) {
			t.Errorf("%s = %v, want %v (in %v)", k, gv, v, got)
		}
	}
}

// --- tasks.test.ts: create ---
