package main

import (
	"strings"
)

// fields is the editable fields present in a body, in the order
// tasko-cloudflare reads them: also the order of `changes` on task.created.
type fields struct {
	present     []string
	name        string
	description *string
	priority    int64
	dueDate     *string
	assigneeID  *int64
}

func (f *fields) has(k string) bool {
	for _, p := range f.present {
		if p == k {
			return true
		}
	}
	return false
}

func (f *fields) drop(k string) {
	for i, p := range f.present {
		if p == k {
			f.present = append(f.present[:i], f.present[i+1:]...)
			return
		}
	}
}

// object is the fields as JSON, as `changes: f` writes them.
func (f *fields) object() *object {
	o := newObject()
	for _, k := range f.present {
		switch k {
		case "name":
			o.set(k, f.name)
		case "description":
			o.set(k, strOrNil(f.description))
		case "priority":
			o.set(k, int(f.priority))
		case "dueDate":
			o.set(k, strOrNil(f.dueDate))
		case "assigneeId":
			if f.assigneeID == nil {
				o.set(k, nil)
			} else {
				o.set(k, int(*f.assigneeID))
			}
		}
	}
	return o
}

func strOrNil(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// readFields reads the editable fields present; required ones must be there.
func readFields(b body, required ...string) (*fields, error) {
	for _, k := range required {
		if !b.has(k) {
			return nil, bad(k + " is required")
		}
	}
	f := &fields{}
	if b.has("name") {
		n, ok := b.str("name")
		if !ok || strings.TrimSpace(n) == "" {
			return nil, bad("name must be a non-empty string")
		}
		f.name = strings.TrimSpace(n)
		f.present = append(f.present, "name")
	}
	if b.has("description") {
		if !b.isNull("description") {
			d, ok := b.str("description")
			if !ok {
				return nil, bad("description must be a string or null")
			}
			f.description = &d
		}
		f.present = append(f.present, "description")
	}
	if b.has("priority") {
		p, ok := b.integer("priority")
		if !ok || p < 1 || p > 4 {
			return nil, bad("priority must be 1 to 4")
		}
		f.priority = p
		f.present = append(f.present, "priority")
	}
	if b.has("dueDate") {
		if !b.isNull("dueDate") {
			d, err := dbDate(b["dueDate"], "dueDate")
			if err != nil {
				return nil, err
			}
			f.dueDate = &d
		}
		f.present = append(f.present, "dueDate")
	}
	if b.has("assigneeId") {
		if !b.isNull("assigneeId") {
			a, ok := b.integer("assigneeId")
			if !ok {
				return nil, bad("assigneeId must be a user id or null")
			}
			f.assigneeID = &a
		}
		f.present = append(f.present, "assigneeId")
	}
	return f, nil
}
