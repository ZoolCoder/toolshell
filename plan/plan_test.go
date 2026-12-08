package plan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func do(context.Context) error { return nil }

func sample() Plan {
	var p Plan
	p.Add(
		Action{Op: OpUpdate, Target: "web", Resource: "b.txt", Detail: "content differs", Do: do},
		Action{Op: OpCreate, Target: "api", Resource: "a.txt", Detail: "missing", Do: do},
		Action{Op: OpManual, Target: "web", Resource: "token", Detail: "mint it in the dashboard"},
	)
	return p
}

func TestWriteSortsAndAligns(t *testing.T) {
	var b bytes.Buffer
	if err := sample().Write(&b); err != nil {
		t.Fatal(err)
	}
	want := "CREATE  api  a.txt  missing\nUPDATE  web  b.txt  content differs\nMANUAL  web  token  mint it in the dashboard\n\n1 of these cannot be automated and are yours to do.\n"
	if b.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", b.String(), want)
	}
}

func TestWriteStripsTerminalEscapes(t *testing.T) {
	p := Plan{Actions: []Action{{Op: OpCreate, Target: "web\x1b]0;owned\x07", Resource: "a\u202etxt.exe",
		Detail: "fine\x1b[2J\nUPDATE  forged  row\u0085", Do: do}}}
	var text, js bytes.Buffer
	if err := p.Write(&text); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteJSON(&js); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{text.String(), js.String()} {
		for _, r := range out {
			if Unsafe(r) {
				t.Fatalf("unsafe %U in %q", r, out)
			}
		}
	}
	if strings.Count(text.String(), "\n") != 1 {
		t.Fatalf("a detail forged a row: %q", text.String())
	}
	// JSON keeps the value for a decoder, escaped.
	var doc struct{ Actions []JSONAction }
	if err := json.Unmarshal(js.Bytes(), &doc); err != nil || doc.Actions[0].Resource != "a\u202etxt.exe" {
		t.Fatalf("decoded %+v %v", doc, err)
	}
}

func TestInvalidActionIsRefused(t *testing.T) {
	p := Plan{Actions: []Action{{Op: OpCreate, Target: "web", Resource: "a"}}}
	if err := p.Write(io.Discard); err == nil {
		t.Fatal("CREATE without Do rendered")
	}
	if err := p.WriteJSON(io.Discard); err == nil {
		t.Fatal("CREATE without Do rendered as JSON")
	}
}

func TestJSONAndDestructive(t *testing.T) {
	p := sample()
	if p.Destructive() {
		t.Fatal("no delete, yet destructive")
	}
	p.Add(Action{Op: OpUpdate, Target: "web", Resource: "c.txt", Detail: "edited outside", Destructive: true, Do: do})
	var b bytes.Buffer
	if err := p.WriteJSON(&b); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Changes, Manual int
		Actions         []JSONAction
	}
	if err := json.Unmarshal(b.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Changes != 3 || doc.Manual != 1 || !p.Destructive() || !doc.Actions[2].Destructive {
		t.Fatalf("doc %+v", doc)
	}
}

func TestSaveIsAtomicAndPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(path, []byte("an older, wider plan"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sample().Save(path, []string{"web"}); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
	s, err := ReadSaved(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Matches(sample()); err != nil {
		t.Fatal(err)
	}
	// An invalid plan fails before anything replaces the saved one.
	bad := Plan{Actions: []Action{{Op: OpCreate}}}
	if err := bad.Save(path, nil); err == nil {
		t.Fatal("invalid plan saved")
	}
	if _, err := ReadSaved(path); err != nil {
		t.Fatalf("failed save broke the old plan: %v", err)
	}
}

func TestLoadSavedRefusesTrailingDataAndOtherVersions(t *testing.T) {
	var b bytes.Buffer
	if err := sample().Snapshot(nil).Write(&b); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSaved(strings.NewReader(b.String() + `{"version":1}`)); err == nil {
		t.Fatal("trailing data accepted")
	}
	if _, err := LoadSaved(strings.NewReader(`{"version":9,"actions":[]}`)); err == nil {
		t.Fatal("version 9 accepted")
	}
}

func TestMatches(t *testing.T) {
	s := sample().Snapshot(nil)
	moved := sample()
	moved.Actions[0].Detail = "content differs again"
	if err := s.Matches(moved); err == nil || !strings.Contains(err.Error(), "reviewed: UPDATE web b.txt: content differs") {
		t.Fatalf("detail change: %v", err)
	}
	fewer := sample()
	fewer.Actions = fewer.Actions[:2]
	if err := s.Matches(fewer); err == nil || !strings.Contains(err.Error(), "it had 3 action(s), there are now 2") {
		t.Fatalf("count change: %v", err)
	}
	digested := sample()
	digested.Actions[1].Digest = "sha256:1"
	if err := s.Matches(digested); err == nil || !strings.Contains(err.Error(), "without content digests") {
		t.Fatalf("missing digest: %v", err)
	}
	saved := digested.Snapshot(nil)
	digested.Actions[1].Digest = "sha256:2"
	if err := saved.Matches(digested); err == nil || !strings.Contains(err.Error(), "the content of api a.txt changed") {
		t.Fatalf("digest change: %v", err)
	}
}

func TestScope(t *testing.T) {
	s := Saved{Targets: []string{"web"}}
	if got, err := s.Scope(nil); err != nil || len(got) != 1 || got[0] != "web" {
		t.Fatalf("Scope(nil) = %v %v", got, err)
	}
	if _, err := s.Scope([]string{"api"}); err == nil {
		t.Fatal("other selection accepted")
	}
}

func TestExitCode(t *testing.T) {
	for err, want := range map[error]int{
		nil: 0, flag.ErrHelp: 0, fmt.Errorf("plan: %w", ErrDrift): 2, ErrManualOnly: 3,
		ErrCancelled: 1, errors.New("boom"): 1,
	} {
		if got := ExitCode(err); got != want {
			t.Errorf("ExitCode(%v) = %d, want %d", err, got, want)
		}
	}
}

func TestRunPlan(t *testing.T) {
	out := filepath.Join(t.TempDir(), "plan.json")
	var stdout, stderr bytes.Buffer
	err := RunPlan(sample(), PlanOptions{JSON: true, Out: out, Targets: []string{"web"}, ExitCode: true, ApplyCmd: "demo apply"}, &stdout, &stderr)
	if !errors.Is(err, ErrDrift) {
		t.Fatalf("err %v", err)
	}
	if !json.Valid(stdout.Bytes()) || !strings.Contains(stderr.String(), "apply it with: demo apply "+out) {
		t.Fatalf("stdout %q stderr %q", stdout.String(), stderr.String())
	}
	if s, err := ReadSaved(out); err != nil || s.Targets[0] != "web" {
		t.Fatalf("saved %+v %v", s, err)
	}
	manual := Plan{Actions: sample().Manual()}
	if err := RunPlan(manual, PlanOptions{ExitCode: true}, io.Discard, io.Discard); !errors.Is(err, ErrManualOnly) {
		t.Fatalf("manual only: %v", err)
	}
	if err := RunPlan(Plan{}, PlanOptions{ExitCode: true}, io.Discard, io.Discard); err != nil {
		t.Fatalf("empty: %v", err)
	}
}

func TestRunApply(t *testing.T) {
	ran := 0
	apply := func(_ context.Context, p Plan, w io.Writer) error {
		ran++
		_, err := fmt.Fprintln(w, "applied")
		return err
	}
	ctx := context.Background()
	deleting := sample()
	deleting.Add(Action{Op: OpDelete, Target: "web", Resource: "old.txt", Detail: "not declared", Do: do})

	var out bytes.Buffer
	if err := RunApply(ctx, deleting, ApplyOptions{}, apply, strings.NewReader(""), &out); !errors.Is(err, ErrCancelled) || ran != 0 {
		t.Fatalf("no answer: %v ran=%d", err, ran)
	}
	if err := RunApply(ctx, deleting, ApplyOptions{StdinConfig: true}, apply, strings.NewReader("yes\n"), io.Discard); err == nil || ran != 0 {
		t.Fatalf("stdin config answered the prompt: %v", err)
	}
	if err := RunApply(ctx, deleting, ApplyOptions{}, apply, strings.NewReader("yes\n"), io.Discard); err != nil || ran != 1 {
		t.Fatalf("yes: %v ran=%d", err, ran)
	}
	if err := RunApply(ctx, deleting, ApplyOptions{Yes: true}, apply, strings.NewReader(""), io.Discard); err != nil || ran != 2 {
		t.Fatalf("-yes: %v ran=%d", err, ran)
	}
	saved := sample().Snapshot(nil)
	if err := RunApply(ctx, deleting, ApplyOptions{Saved: &saved, Yes: true}, apply, nil, io.Discard); err == nil || ran != 2 {
		t.Fatalf("drifted saved plan applied: %v", err)
	}
	manual := Plan{Actions: sample().Manual()}
	if err := RunApply(ctx, manual, ApplyOptions{}, apply, nil, io.Discard); err != nil || ran != 2 {
		t.Fatalf("manual only ran apply: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := RunApply(cancelled, sample(), ApplyOptions{}, apply, nil, io.Discard); !errors.Is(err, context.Canceled) || ran != 2 {
		t.Fatalf("cancelled context ran apply: %v", err)
	}
}

func TestCleanOutput(t *testing.T) {
	got := CleanOutput(`{"a\u001b":"x\u001b[2Jy","n":1.50,"list":["\u202eok"]}`)
	var doc map[string]any
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["a"] != "x[2Jy" || doc["list"].([]any)[0] != "ok" || !strings.Contains(got, "1.50") {
		t.Fatalf("CleanOutput = %s", got)
	}
	if got := CleanOutput("plain \x1b[31mred\x1b[0m\ttab"); got != "plain [31mred[0m\ttab" {
		t.Fatalf("text: %q", got)
	}
}

func TestInterruptibleCancelsOnSignal(t *testing.T) {
	ctx, stop := Interruptible(context.Background())
	defer stop()
	p, _ := os.FindProcess(os.Getpid())
	if err := p.Signal(os.Interrupt); err != nil {
		t.Skip(err)
	}
	<-ctx.Done()
}

func TestUnknownOpIsRefused(t *testing.T) {
	p := Plan{Actions: []Action{{Op: Op("\x1b[2J"), Target: "web", Resource: "a", Do: do}}}
	var b bytes.Buffer
	if err := p.Write(&b); err == nil || strings.ContainsRune(err.Error(), 0x1b) {
		t.Fatalf("unknown op: %v", err)
	}
}

func TestMatchesSeesANewOverwrite(t *testing.T) {
	s := sample().Snapshot(nil)
	now := sample()
	now.Actions[0].Destructive = true
	if err := s.Matches(now); err == nil || !strings.Contains(err.Error(), "now overwrites") {
		t.Fatalf("new overwrite: %v", err)
	}
}

func TestUnsafeKeepsJoinersAndScripts(t *testing.T) {
	for _, s := range []string{"می\u200cخواهم", "👩\u200d💻", "مرحبا", "日本語", "tab\there\nnext"} {
		if got := Clean(s); got != s {
			t.Errorf("Clean(%q) = %q", s, got)
		}
	}
	for _, r := range []rune{0x1b, 0x9b, 0x202e, 0x2066, 0x061c, 0x200b, 0xfe0f, 0xe0041, 0x2065, 0x2028} {
		if !Unsafe(r) {
			t.Errorf("%U is not unsafe", r)
		}
	}
}

func TestWriteAlignsByRunes(t *testing.T) {
	p := Plan{Actions: []Action{
		{Op: OpCreate, Target: "مرحبا", Resource: "a", Detail: "x", Do: do},
		{Op: OpCreate, Target: "zzzzz", Resource: "b", Detail: "y", Do: do},
	}}
	var b bytes.Buffer
	if err := p.Write(&b); err != nil {
		t.Fatal(err)
	}
	if want := "CREATE  zzzzz  b  y\nCREATE  مرحبا  a  x\n"; b.String() != want {
		t.Fatalf("got %q, want %q", b.String(), want)
	}
}
