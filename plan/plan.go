// Package plan is the core of a reconcile tool: the ordered list of changes
// it intends to make, the saved copy a person reviewed, and the plan and apply
// steps every such tool runs. It performs no I/O of its own beyond writing
// what it is given: a provider reads live state and hands in actions whose Do
// closures carry the writes.
//
// Everything it prints passes through Clean or Line first, because a plan
// shows text from outside the tool, such as package names and API errors,
// and that text must not steer the terminal that shows it.
package plan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// Op is the kind of change an action makes.
type Op string

const (
	OpCreate Op = "CREATE"
	OpUpdate Op = "UPDATE"
	OpDelete Op = "DELETE"
	// OpManual is a change a person must make outside the tool. It renders in
	// the plan but never runs, so a plan that still lists one after an apply
	// is not a failure to converge.
	OpManual Op = "MANUAL"
)

// Action is one intended change. Do performs it and must be idempotent, so a
// rerun after a partial apply is safe. Do is nil exactly when Op is OpManual.
type Action struct {
	Op       Op
	Target   string // the config target the change belongs to
	Resource string // the thing being changed inside the target
	Detail   string // human-readable, never a secret value
	// Digest, when set, fingerprints the content Do will write, so a saved
	// plan notices a source that changed without changing its Detail.
	Digest string
	// Destructive marks a change that is no delete but loses something the
	// tool did not write, such as an edit made outside it. It needs the same
	// confirmation as a delete.
	Destructive bool
	Do          func(context.Context) error
}

func (a Action) destroys() bool { return a.Op == OpDelete || a.Destructive }

// valid enforces a known Op, and that Do is nil exactly when Op is OpManual.
func (a Action) valid() error {
	switch a.Op {
	case OpCreate, OpUpdate, OpDelete, OpManual:
	default:
		return fmt.Errorf("invalid action %q %s %s: unknown op", Line(string(a.Op)), Line(a.Target), Line(a.Resource))
	}
	if manual := a.Op == OpManual; manual != (a.Do == nil) {
		return fmt.Errorf("invalid action %s %s %s: Do must be nil exactly when Op is %s", a.Op, Line(a.Target), Line(a.Resource), OpManual)
	}
	return nil
}

// Plan is the ordered list of changes.
type Plan struct {
	Actions []Action
}

// Add appends actions.
func (p *Plan) Add(actions ...Action) { p.Actions = append(p.Actions, actions...) }

// Empty reports a plan with nothing to do, MANUAL included.
func (p Plan) Empty() bool { return len(p.Actions) == 0 }

// Validate reports every action whose Do does not match its Op.
func (p Plan) Validate() error {
	var errs []error
	for _, a := range p.Actions {
		errs = append(errs, a.valid())
	}
	return errors.Join(errs...)
}

// sorted is a stable order, so two runs of an unchanged config print the same
// plan and a diff between them means something.
func (p Plan) sorted() []Action {
	out := slices.Clone(p.Actions)
	slices.SortStableFunc(out, func(a, b Action) int {
		return cmp.Or(cmp.Compare(a.Target, b.Target), cmp.Compare(a.Resource, b.Resource))
	})
	return out
}

func (p Plan) filter(keep func(Action) bool) []Action {
	var out []Action
	for _, a := range p.Actions {
		if keep(a) {
			out = append(out, a)
		}
	}
	return out
}

// Manual returns the actions no tool can perform.
func (p Plan) Manual() []Action { return p.filter(func(a Action) bool { return a.Op == OpManual }) }

// Executable is what apply will actually run.
func (p Plan) Executable() []Action { return p.filter(func(a Action) bool { return a.Op != OpManual }) }

// Destructive reports whether the plan deletes anything or overwrites what
// the tool did not write, so a caller can insist on confirmation first.
func (p Plan) Destructive() bool { return slices.ContainsFunc(p.Actions, Action.destroys) }

// Write renders the plan as aligned columns. Every field is cut to one clean
// line, so a detail cannot forge the row after it or send a terminal escape.
func (p Plan) Write(w io.Writer) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p.Empty() {
		_, err := fmt.Fprintln(w, "no changes: everything matches the config")
		return err
	}
	type row struct{ op, target, resource, detail string }
	var rows []row
	opW, targetW, resW := 0, 0, 0
	for _, a := range p.sorted() {
		r := row{string(a.Op), Line(a.Target), Line(a.Resource), Line(a.Detail)}
		opW, targetW, resW = max(opW, width(r.op)), max(targetW, width(r.target)), max(resW, width(r.resource))
		rows = append(rows, r)
	}
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%-*s  %-*s  %-*s  %s\n", opW, r.op, targetW, r.target, resW, r.resource, r.detail)
	}
	if manual := p.Manual(); len(manual) > 0 {
		fmt.Fprintf(&b, "\n%d of these cannot be automated and are yours to do.\n", len(manual))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// width is what fmt pads by: runes, not bytes.
func width(s string) int { return utf8.RuneCountInString(s) }

// JSONAction is one action in the machine-readable plan.
type JSONAction struct {
	Op       string `json:"op"`
	Target   string `json:"target"`
	Resource string `json:"resource"`
	Detail   string `json:"detail"`
	Manual   bool   `json:"manual"`
	// Destructive is true for a delete and for an overwrite of what the tool
	// did not write: what apply asks a person to confirm.
	Destructive bool `json:"destructive"`
}

// WriteJSON renders the plan for a CI step, a dashboard or an agent. Unsafe
// characters are escaped, so a terminal showing it stays safe while a
// decoder still gets the real value.
func (p Plan) WriteJSON(w io.Writer) error {
	if err := p.Validate(); err != nil {
		return err
	}
	out := struct {
		Changes int          `json:"changes"`
		Manual  int          `json:"manual"`
		Actions []JSONAction `json:"actions"`
	}{Changes: len(p.Executable()), Manual: len(p.Manual()), Actions: []JSONAction{}}
	for _, a := range p.sorted() {
		out.Actions = append(out.Actions, JSONAction{
			Op: string(a.Op), Target: a.Target, Resource: a.Resource, Detail: a.Detail,
			Manual: a.Op == OpManual, Destructive: a.destroys(),
		})
	}
	return WriteIndented(w, out)
}
