// Package mcp is a stdio MCP server for a CLI: newline-delimited JSON-RPC 2.0
// on stdin/stdout, where every tool is one of the CLI's own commands run
// in-process, or a Go function. An agent sees what the CLI prints and can do
// nothing the CLI would not do. There is no generic "run" tool, every value is
// passed as -flag=value or as a positional that cannot start with "-", so
// none can be read as a flag of its own, and each command runs with an empty
// stdin, so any confirmation prompt fails closed.
//
// A tool marked Plan saves the plan the command writes and answers with a
// plan_id; a tool marked Apply takes only that id. An agent therefore cannot
// apply a plan body it wrote itself. A plan_id works once and expires after
// PlanTTL, so an agent cannot replay a plan or apply one the world has moved
// on from.
//
// Every call is logged, arguments but never output, and everything a tool
// returns has the characters that steer a terminal removed.
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zoolcoder/toolshell/activity"
	"github.com/zoolcoder/toolshell/plan"
)

// Protocol is the MCP revision the server answers initialize with.
const Protocol = "2025-06-18"

// Prop is one input of a tool and the flag it becomes.
type Prop struct {
	Name, Type, Desc string // Type: string | boolean | number | integer | array
	Flag             string
	Required         bool
	// Positional passes a string value as a bare argument after the command,
	// in table order and before the flags, instead of as -Flag=value. A value
	// that is empty or starts with "-" is refused, so it cannot be read as a
	// flag. The CLI must read its positionals before its flags, as a verb
	// and an address are read in "mailbox add <address> -flag=v"; a
	// flag.FlagSet stops at the first bare argument, so for one that expects
	// positionals last, use Tool.Build. A Plan tool takes no positionals.
	Positional bool
	// Secret keeps the value out of the audit log.
	Secret bool
}

// Opt is an optional input.
func Opt(name, typ, desc, flag string) Prop {
	return Prop{Name: name, Type: typ, Desc: desc, Flag: flag}
}

// Req is a required input.
func Req(name, typ, desc, flag string) Prop {
	return Prop{Name: name, Type: typ, Desc: desc, Flag: flag, Required: true}
}

// Arg is a required positional string input, such as the address in
// "mailbox add <address>".
func Arg(name, desc string) Prop {
	return Prop{Name: name, Type: "string", Desc: desc, Required: true, Positional: true}
}

// Tool is one MCP tool, backed by a CLI command or by a Go function.
type Tool struct {
	Name, Desc string
	Cmd        []string // the command and any fixed arguments before the flags
	Props      []Prop
	Tail       []string // fixed arguments after the flags, such as -json
	Write      bool     // changes state outside this machine
	Edits      bool     // writes files the user owns, such as a manifest, but deletes nothing
	Local      bool     // reads only this machine's files: no network, no other program's state
	Plan       bool     // saves the plan the command writes and returns plan_id
	Apply      bool     // takes plan_id and runs Server.ApplyCmd on the saved plan

	// Build, when set, turns the input into the command line instead of
	// Cmd, Props and Tail, for a tool whose arguments depend on each other.
	// Props still describe the input schema. Its output is not checked, so
	// it must refuse a value that could be read as a flag, and it must not
	// take a person's confirmation from the input: the agent writes the
	// input. A Plan tool cannot have one.
	Build func(in map[string]any) ([]string, error)
	// Func, when set, is the tool: the server calls it instead of running a
	// command. Plan and Apply do not apply to it.
	Func func(in map[string]any) (string, error)
}

// Prompts serves skills as MCP prompts; see Skills for an embed.FS of
// SKILL.md files.
type Prompts interface {
	Names() []string
	Description(name string) string
	Text(name string) string
}

// Server answers MCP requests for one CLI.
type Server struct {
	Name, Version, Instructions string
	Tools                       []Tool
	Prompts                     Prompts // optional
	Resources                   []Resource

	// Run is the CLI itself: the same function main calls.
	Run func(args []string, stdin io.Reader, stdout, stderr io.Writer) error
	// Result reports errors that are an answer rather than a failure, such as
	// an exit code that means "drift found". Optional.
	Result func(error) bool

	// StateDir holds saved plans; required when a tool sets Plan or Apply.
	StateDir string
	// ApplyCmd is the command a saved plan is applied with; default "apply".
	ApplyCmd []string
	// OutFlag is the flag the plan command writes its plan file to; default "out".
	OutFlag string
	// Cancelled maps the error the CLI returns when a confirmation it cannot
	// get stops an apply to the message the agent sees, and returns any other
	// error unchanged. An error it rewrites leaves the plan unspent, so the
	// person can still apply it with the command the message names; quote
	// that command with ShellJoin. Optional.
	Cancelled func(err error, args []string) error

	// ApplyFlag is the flag apply takes the plan file with, as in
	// "apply -plan=<file>"; empty passes the file as the last argument.
	ApplyFlag string
	// PlanFromStdout saves what the plan command prints as the plan, for a
	// CLI whose plan -json output is the file apply reads; OutFlag is then
	// unused.
	PlanFromStdout bool
	// PlanTTL is how long a saved plan stays appliable; 0 means
	// DefaultPlanTTL. A plan is shown to a person, and an old one was
	// approved for a world that has moved on.
	PlanTTL time.Duration
	// Refused reports an apply error that stopped before anything changed,
	// so the plan stays unspent until it expires. plan.ErrCancelled and an
	// error Cancelled rewrites count as refused too. Any other apply spends
	// the plan. Optional.
	Refused func(error) bool
	// Audit logs every call: the tool, its input as JSON with Secret props
	// masked, and whether it worked, never its output. Nil logs to
	// mcp-calls.jsonl in StateDir, or nowhere when StateDir is empty.
	Audit *activity.Log
}

// DefaultPlanTTL is how long a saved plan stays appliable when
// Server.PlanTTL is 0.
const DefaultPlanTTL = 10 * time.Minute

// ErrNoTool is returned for a tools/call naming a tool the server lacks.
var ErrNoTool = errors.New("unknown tool")

type request struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Error is a JSON-RPC error.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Response is a JSON-RPC response.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Serve reads requests from in until EOF and writes replies to out.
func (s *Server) Serve(in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	enc := json.NewEncoder(out)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(Response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &Error{-32700, "parse error"}})
			continue
		}
		resp, reply := s.handle(req)
		if reply {
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}

// handle answers one message; notifications (no id) produce no reply.
func (s *Server) handle(req request) (Response, bool) {
	resp := Response{JSONRPC: "2.0", ID: req.ID}
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return resp, false
	}
	switch req.Method {
	case "initialize":
		caps := map[string]any{"tools": map[string]any{}}
		if s.Prompts != nil {
			caps["prompts"] = map[string]any{}
		}
		if len(s.Resources) > 0 {
			caps["resources"] = map[string]any{}
		}
		result := map[string]any{
			"protocolVersion": Protocol,
			"capabilities":    caps,
			"serverInfo":      map[string]any{"name": s.Name, "version": s.Version},
		}
		if s.Instructions != "" {
			result["instructions"] = s.Instructions
		}
		resp.Result = result
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		list := []map[string]any{}
		for _, t := range s.Tools {
			list = append(list, map[string]any{"name": t.Name, "description": t.Desc,
				"inputSchema": t.schema(), "annotations": t.annotations()})
		}
		resp.Result = map[string]any{"tools": list}
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			resp.Error = &Error{-32602, "invalid params"}
			break
		}
		text, err := s.Call(params.Name, params.Arguments)
		if errors.Is(err, ErrNoTool) {
			resp.Error = &Error{-32602, plan.Clean(err.Error())}
			break
		}
		result := map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
		if err != nil {
			result["content"] = []map[string]any{{"type": "text", "text": strings.TrimSpace(text + "\nerror: " + err.Error())}}
			result["isError"] = true
		}
		resp.Result = result
	case "resources/list":
		list := []map[string]any{}
		for _, r := range s.Resources {
			list = append(list, map[string]any{"uri": r.URI, "name": r.Name, "description": r.Desc, "mimeType": r.mime()})
		}
		resp.Result = map[string]any{"resources": list}
	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(req.Params, &params)
		text, mime, err := s.ReadResource(params.URI)
		if err != nil {
			resp.Error = &Error{-32002, plan.Clean(err.Error())}
			break
		}
		resp.Result = map[string]any{"contents": []map[string]any{{"uri": params.URI, "mimeType": mime, "text": plan.Clean(text)}}}
	case "prompts/list":
		list := []map[string]any{}
		if s.Prompts != nil {
			for _, name := range s.Prompts.Names() {
				list = append(list, map[string]any{"name": name, "description": s.Prompts.Description(name)})
			}
		}
		resp.Result = map[string]any{"prompts": list}
	case "prompts/get":
		var params struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(req.Params, &params)
		text := ""
		if s.Prompts != nil {
			text = s.Prompts.Text(params.Name)
		}
		if text == "" {
			resp.Error = &Error{-32602, "unknown prompt: " + plan.Line(params.Name)}
			break
		}
		resp.Result = map[string]any{
			"description": s.Prompts.Description(params.Name),
			"messages":    []map[string]any{{"role": "user", "content": map[string]any{"type": "text", "text": text}}},
		}
	default:
		resp.Error = &Error{-32601, "method not found: " + plan.Line(req.Method)}
	}
	return resp, true
}

// Call runs one tool with the agent's arguments and returns its output, with
// the characters that steer a terminal removed. Every call is audited, a
// refused one too. An error comes back wrapped: compare it with errors.Is.
func (s *Server) Call(name string, in map[string]any) (string, error) {
	for _, t := range s.Tools {
		if t.Name == name {
			text, err := s.call(t, in)
			s.audit(t, in, err)
			if err != nil {
				err = cleanError{err}
			}
			return text, err
		}
	}
	return "", fmt.Errorf("%w: %s", ErrNoTool, plan.Line(name))
}

func (s *Server) call(t Tool, in map[string]any) (string, error) {
	switch {
	case t.Func != nil:
		text, err := t.Func(in)
		return plan.CleanOutput(text), err
	case t.Apply:
		return s.applyPlan(scalar(in["plan_id"]))
	case t.Plan && (t.Build != nil || slices.ContainsFunc(t.Props, func(p Prop) bool { return p.Positional })):
		return "", fmt.Errorf("mcp: plan tool %s takes flags only: apply repeats them before the plan file", t.Name)
	}
	var args []string
	var err error
	if t.Build != nil {
		args, err = t.Build(in)
	} else {
		args, err = t.Args(in)
	}
	if err != nil {
		return "", err
	}
	if t.Plan {
		return s.savePlan(args, args[len(t.Cmd):])
	}
	return s.Exec(args)
}

// maxAuditDetail caps one audit entry, so a huge input cannot fill the disk
// or hide the log from a reader with a line limit.
const maxAuditDetail = 4 << 10

func (s *Server) audit(t Tool, in map[string]any, err error) {
	log := s.Audit
	if log == nil {
		if s.StateDir == "" {
			return
		}
		log = &activity.Log{Path: filepath.Join(s.StateDir, "mcp-calls.jsonl")}
	}
	masked := make(map[string]any, len(in))
	for k, v := range in {
		masked[k] = v
	}
	for _, p := range t.Props {
		if _, ok := masked[p.Name]; ok && p.Secret {
			masked[p.Name] = "[secret]"
		}
	}
	raw, _ := json.Marshal(masked)
	detail := plan.Clean(string(raw))
	if len(detail) > maxAuditDetail {
		detail = strings.ToValidUTF8(detail[:maxAuditDetail], "") + "..."
	}
	_ = log.Append(activity.Entry{At: time.Now(), Kind: "mcp", Target: t.Name, Detail: detail, OK: err == nil})
}

// cleanError removes unsafe characters from an error's text and keeps the
// error itself for errors.Is.
type cleanError struct{ error }

func (e cleanError) Error() string { return plan.Clean(e.error.Error()) }
func (e cleanError) Unwrap() error { return e.error }

// Exec runs one command with an empty stdin and returns what it printed:
// stdout, then stderr, with the characters that steer a terminal removed.
func (s *Server) Exec(args []string) (string, error) {
	var stdout, stderr bytes.Buffer
	err := s.Run(args, strings.NewReader(""), &stdout, &stderr)
	text := plan.CleanOutput(strings.TrimSpace(stdout.String()))
	if e := plan.Clean(strings.TrimSpace(stderr.String())); e != "" {
		text = strings.TrimSpace(text + "\n\n" + e)
	}
	if err != nil && s.Result != nil && s.Result(err) {
		err = nil
	}
	return text, err
}

func (t Tool) schema() map[string]any {
	props := map[string]any{}
	var required []string
	for _, pr := range t.Props {
		s := map[string]any{"type": pr.Type}
		if pr.Desc != "" {
			s["description"] = pr.Desc
		}
		if pr.Type == "array" {
			s["items"] = map[string]any{"type": "string"}
		}
		props[pr.Name] = s
		if pr.Required {
			required = append(required, pr.Name)
		}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func (t Tool) annotations() map[string]any {
	return map[string]any{
		"readOnlyHint":    !t.Write && !t.Edits && !t.Apply,
		"destructiveHint": t.Write,
		"idempotentHint":  !t.Write && !t.Edits,
		"openWorldHint":   !t.Local,
	}
}

// Resource is a document an agent can read without calling a tool, such as
// the config file. Read runs on every resources/read, so it is never stale.
type Resource struct {
	URI, Name, Desc string
	MIME            string // default text/plain
	Read            func() (string, error)
}

func (r Resource) mime() string {
	if r.MIME == "" {
		return "text/plain"
	}
	return r.MIME
}

// ErrNoResource is returned for a resources/read naming a resource the server
// lacks.
var ErrNoResource = errors.New("unknown resource")

// ReadResource returns one resource's text and media type.
func (s *Server) ReadResource(uri string) (string, string, error) {
	for _, r := range s.Resources {
		if r.URI == uri {
			text, err := r.Read()
			return text, r.mime(), err
		}
	}
	return "", "", fmt.Errorf("%w: %s", ErrNoResource, plan.Line(uri))
}

// Args turns the tool input into a command line: the command, positional
// values, flags, then the fixed tail.
func (t Tool) Args(in map[string]any) ([]string, error) {
	args := append([]string{}, t.Cmd...)
	var flags []string
	for _, pr := range t.Props {
		v, ok := in[pr.Name]
		if !ok || v == nil {
			if pr.Required {
				return nil, fmt.Errorf("%s is required", pr.Name)
			}
			continue
		}
		if err := checkValue(pr.Name, v); err != nil {
			return nil, err
		}
		switch {
		case pr.Positional:
			s := scalar(v)
			if s == "" || strings.HasPrefix(s, "-") {
				return nil, fmt.Errorf("%s %q is not valid", pr.Name, plan.Line(s))
			}
			args = append(args, s)
		case pr.Type == "boolean":
			if b, _ := v.(bool); b {
				flags = append(flags, "-"+pr.Flag)
			}
		case pr.Type == "array":
			list := anyStrings(v)
			if pr.Required && len(list) == 0 {
				return nil, fmt.Errorf("%s needs at least one value", pr.Name)
			}
			for _, s := range list {
				flags = append(flags, "-"+pr.Flag+"="+s)
			}
		default:
			s := scalar(v)
			if pr.Required && s == "" {
				return nil, fmt.Errorf("%s is required", pr.Name)
			}
			flags = append(flags, "-"+pr.Flag+"="+s)
		}
	}
	return append(append(args, flags...), t.Tail...), nil
}

// checkValue refuses a value with a line break or another character that
// steers a terminal: no flag needs one, and the value may be echoed in a
// command a person is asked to run.
func checkValue(name string, v any) error {
	values := anyStrings(v)
	if _, list := v.([]any); !list {
		values = []string{scalar(v)}
	}
	for _, s := range values {
		if strings.ContainsFunc(s, func(r rune) bool { return r == '\n' || plan.Unsafe(r) }) {
			return fmt.Errorf("%s holds a line break or control character", name)
		}
	}
	return nil
}

// ShellJoin quotes args for a POSIX shell, for the terminal command a
// Cancelled message asks a person to run.
func ShellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(quoted, " ")
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, notShellWord) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// notShellWord is a rune a shell could read as syntax.
func notShellWord(r rune) bool {
	word := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_@%+=:,./-", r)
	return !word
}

func scalar(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprint(int64(x))
		}
		return fmt.Sprint(x)
	case bool:
		return fmt.Sprint(x)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func anyStrings(v any) []string {
	var out []string
	switch list := v.(type) {
	case []any:
		for _, e := range list {
			out = append(out, scalar(e))
		}
	case string:
		out = append(out, list)
	}
	return out
}
