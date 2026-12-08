package plan

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

// The errors RunPlan and RunApply return that are answers rather than
// failures. ExitCode maps them to the exit codes every reconcile tool shares.
var (
	// ErrDrift is RunPlan's answer under ExitCode when changes are outstanding.
	ErrDrift = errors.New("the live state differs from the config")
	// ErrManualOnly is RunPlan's answer under ExitCode when nothing but
	// MANUAL items is outstanding.
	ErrManualOnly = errors.New("only manual items are outstanding")
	// ErrCancelled is RunApply's answer when nobody confirmed a destructive
	// plan.
	ErrCancelled = errors.New("cancelled")
)

// ExitCode is the process exit code for what a command returned: 0 for
// success and for -h, 2 for ErrDrift, 3 for ErrManualOnly and 1 for any other
// error.
func ExitCode(err error) int {
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, ErrDrift):
		return 2
	case errors.Is(err, ErrManualOnly):
		return 3
	}
	return 1
}

// Interruptible is ctx cancelled by Ctrl-C or SIGTERM, so an apply stops
// between actions, and an action that honours its context stops inside one,
// instead of the process dying mid-write. Call stop when the command ends: a
// second Ctrl-C after it kills the process as usual.
func Interruptible(ctx context.Context) (_ context.Context, stop context.CancelFunc) {
	return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
}

// Confirm prints prompt and reports whether the answer on stdin is yes. No
// answer, as from an empty or closed stdin, is a no.
func Confirm(stdin io.Reader, stdout io.Writer, prompt string) bool {
	_, _ = fmt.Fprint(stdout, prompt)
	var answer string
	if _, err := fmt.Fscanln(stdin, &answer); err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(answer), "yes")
}

// PlanOptions are the plan command's switches.
type PlanOptions struct {
	JSON     bool     // write the JSON document instead of the table
	Out      string   // save the plan to this file for a later apply
	Targets  []string // the selection the plan was made for, saved with it
	ExitCode bool     // return ErrDrift for changes and ErrManualOnly for manual-only
	// ApplyCmd is the command named after a save, such as "mytool apply".
	ApplyCmd string
}

// RunPlan is the plan command once the plan is built: it prints the plan,
// saves it when asked, and answers drift with an error when asked.
func RunPlan(p Plan, o PlanOptions, stdout, stderr io.Writer) error {
	write := p.Write
	if o.JSON {
		write = p.WriteJSON
	}
	if err := write(stdout); err != nil {
		return err
	}
	if o.Out != "" {
		if err := p.Save(o.Out, o.Targets); err != nil {
			return err
		}
		// With -json, stdout is the document; the notice must not break it.
		notice := stdout
		if o.JSON {
			notice = stderr
		}
		_, _ = fmt.Fprintf(notice, "\nsaved to %s; apply it with: %s %s\n", o.Out, o.ApplyCmd, o.Out)
	}
	if o.ExitCode {
		switch {
		case len(p.Executable()) > 0:
			return ErrDrift
		case len(p.Manual()) > 0:
			return ErrManualOnly
		}
	}
	return nil
}

// ApplyOptions are the apply command's switches.
type ApplyOptions struct {
	// Saved is the reviewed plan the fresh one must match; nil applies the
	// fresh plan as it is.
	Saved *Saved
	// Yes skips the confirmation a destructive plan needs.
	Yes bool
	// StdinConfig says the config came from stdin, so stdin cannot answer the
	// confirmation: a destructive plan then needs Yes.
	StdinConfig bool
}

// RunApply is the apply command once the fresh plan is built: it refuses a
// plan that differs from the saved one, prints the plan, asks before a
// destructive change and then runs apply. A plan with nothing executable is
// done without calling apply.
func RunApply(ctx context.Context, p Plan, o ApplyOptions, apply func(context.Context, Plan, io.Writer) error, stdin io.Reader, stdout io.Writer) error {
	if o.Saved != nil {
		if err := o.Saved.Matches(p); err != nil {
			return err
		}
	}
	if err := p.Write(stdout); err != nil {
		return err
	}
	if len(p.Executable()) == 0 {
		return nil
	}
	if p.Destructive() && !o.Yes {
		if o.StdinConfig {
			return errors.New("this plan deletes or overwrites things and the config came from stdin; pass -yes to confirm")
		}
		if !Confirm(stdin, stdout, "\nthis plan deletes or overwrites things. type yes to continue: ") {
			return ErrCancelled
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stdout)
	return apply(ctx, p, stdout)
}
