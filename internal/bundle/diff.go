package bundle

import "sort"

// Change is a name-level difference category.
type Change string

const (
	Added     Change = "added"
	Changed   Change = "changed"
	Removed   Change = "removed"
	Unchanged Change = "unchanged"
)

// Entry is one row of a name-level diff. It never carries values.
type Entry struct {
	Name   string `json:"name"`
	Change Change `json:"change"`
}

// Summary groups names by change category.
type Summary struct {
	Added     []string `json:"added"`
	Changed   []string `json:"changed"`
	Removed   []string `json:"removed"`
	Unchanged []string `json:"unchanged"`
}

// NoOp reports whether nothing changes.
func (s Summary) NoOp() bool { return len(s.Added)+len(s.Changed)+len(s.Removed) == 0 }

// Affected lists names that change, sorted.
func (s Summary) Affected() []string {
	out := append(append(append([]string{}, s.Added...), s.Changed...), s.Removed...)
	sort.Strings(out)
	return out
}

// Diff compares values in memory and returns names only.
func Diff(base, next Bundle) Summary {
	s := Summary{Added: []string{}, Changed: []string{}, Removed: []string{}, Unchanged: []string{}}
	for _, k := range next.Names() {
		ov, ok := base.m[k]
		switch {
		case !ok:
			s.Added = append(s.Added, k)
		case ov != next.m[k]:
			s.Changed = append(s.Changed, k)
		default:
			s.Unchanged = append(s.Unchanged, k)
		}
	}
	for _, k := range base.Names() {
		if _, ok := next.m[k]; !ok {
			s.Removed = append(s.Removed, k)
		}
	}
	return s
}

// Compare is the state of one name across two environments.
type Compare string

const (
	Same         Compare = "same"
	Different    Compare = "different"
	OnlyLeft     Compare = "only_left"
	OnlyRight    Compare = "only_right"
	Inaccessible Compare = "inaccessible"
)

// CompareEntry is one row of an environment comparison.
type CompareEntry struct {
	Name  string  `json:"name"`
	State Compare `json:"state"`
}

// CompareBundles compares two bundles by name. Pass nil for a side that could
// not be read; every row is then reported as inaccessible on that side.
func CompareBundles(left, right *Bundle) []CompareEntry {
	names := map[string]bool{}
	if left != nil {
		for k := range left.m {
			names[k] = true
		}
	}
	if right != nil {
		for k := range right.m {
			names[k] = true
		}
	}
	keys := make([]string, 0, len(names))
	for k := range names {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]CompareEntry, 0, len(keys))
	for _, k := range keys {
		if left == nil || right == nil {
			out = append(out, CompareEntry{k, Inaccessible})
			continue
		}
		lv, lok := left.m[k]
		rv, rok := right.m[k]
		st := Same
		switch {
		case lok && !rok:
			st = OnlyLeft
		case !lok && rok:
			st = OnlyRight
		case lv != rv:
			st = Different
		}
		out = append(out, CompareEntry{k, st})
	}
	return out
}
