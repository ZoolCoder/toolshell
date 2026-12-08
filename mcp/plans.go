package mcp

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zoolcoder/toolshell/fsutil"
	"github.com/zoolcoder/toolshell/plan"
	"github.com/zoolcoder/toolshell/xdg"
)

// savedFlags is what a Plan tool keeps so the Apply tool repeats the same
// flags without the agent restating them.
type savedFlags struct {
	Flags []string `json:"flags"`
}

var planIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// keepPlans is how long plan files stay in the plans directory. Past
// PlanTTL the server no longer applies them, but a person may still apply a
// refused one from a terminal.
const keepPlans = 24 * time.Hour

// StateDir is $XDG_STATE_HOME/<app>, or ~/.local/state/<app>.
func StateDir(app string) string { return xdg.StateDir(app) }

func (s *Server) plansDir() (string, error) {
	if s.StateDir == "" {
		return "", errors.New("mcp: Server.StateDir is not set")
	}
	return filepath.Join(s.StateDir, "plans"), nil
}

// privateDir makes dir if needed and refuses one that is a symlink or that
// another user could write to, such as one planted in a shared temp
// directory: whoever can write there can swap a saved plan.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("mcp: %s must be a directory only you can open (mode 0700)", dir)
	}
	return nil
}

func (s *Server) ttl() time.Duration {
	if s.PlanTTL > 0 {
		return s.PlanTTL
	}
	return DefaultPlanTTL
}

// savePlan runs the plan command and keeps the plan in the plans directory
// under a new random id, with the flags apply repeats. The plan is the file
// the command writes to -OutFlag, or with PlanFromStdout what it prints.
func (s *Server) savePlan(args, flags []string) (string, error) {
	dir, err := s.plansDir()
	if err != nil {
		return "", err
	}
	if err := privateDir(dir); err != nil {
		return "", err
	}
	prune(dir, time.Now().Add(-keepPlans))

	saved, stdout, err := s.runPlan(dir, args)
	if err != nil {
		return stdout, err
	}
	sidecar, _ := json.Marshal(savedFlags{Flags: withoutJSON(flags)})
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b)
	if err := fsutil.WriteFile(filepath.Join(dir, id+".plan"), saved, 0o600); err != nil {
		return "", err
	}
	// The sidecar is written last: its time is the plan's age.
	if err := fsutil.WriteFile(filepath.Join(dir, id+".flags.json"), sidecar, 0o600); err != nil {
		return "", err
	}
	reply := []byte(plan.CleanOutput(strings.TrimSpace(stdout)))
	if !json.Valid(reply) {
		reply, _ = json.Marshal(string(reply))
	}
	return fmt.Sprintf("{\"plan_id\": %q,\n\"plan\": %s}", id, reply), nil
}

// runPlan runs the plan command and returns the plan file's bytes and what
// the command printed; on failure, the error and the command's stderr.
func (s *Server) runPlan(dir string, args []string) (saved []byte, stdout string, err error) {
	run := args
	var scratch string
	if !s.PlanFromStdout {
		f, err := os.CreateTemp(dir, "plan-*.tmp")
		if err != nil {
			return nil, "", err
		}
		_ = f.Close()
		scratch = f.Name()
		defer func() { _ = os.Remove(scratch) }()
		out := s.OutFlag
		if out == "" {
			out = "out"
		}
		run = append(append([]string{}, args...), "-"+out+"="+scratch)
	}
	var outBuf, errBuf bytes.Buffer
	if err := s.Run(run, strings.NewReader(""), &outBuf, &errBuf); err != nil {
		if s.Result == nil || !s.Result(err) {
			return nil, plan.Clean(strings.TrimSpace(errBuf.String())), err
		}
	}
	if s.PlanFromStdout {
		return outBuf.Bytes(), outBuf.String(), nil
	}
	saved, err = os.ReadFile(scratch)
	return saved, outBuf.String(), err
}

// applyPlan applies a saved plan once. It refuses an id older than PlanTTL,
// claims the plan with a claim file only one caller can create, and spends
// the plan after the apply ran. An apply refused before anything changed
// gives the plan back.
func (s *Server) applyPlan(id string) (string, error) {
	if !planIDPattern.MatchString(id) {
		return "", fmt.Errorf("plan_id %q is not one the plan tool returned", id)
	}
	dir, err := s.plansDir()
	if err != nil {
		return "", err
	}
	if err := privateDir(dir); err != nil {
		return "", err
	}
	file := filepath.Join(dir, id+".plan")
	sidecarPath := filepath.Join(dir, id+".flags.json")
	info, err := os.Stat(sidecarPath)
	if err != nil {
		return "", fmt.Errorf("no saved plan %s: it was applied already or never made; call the plan tool first", id)
	}
	if age := time.Since(info.ModTime()); age > s.ttl() {
		return "", fmt.Errorf("plan %s is %s old, older than %s: call the plan tool again and show the user the new plan",
			id, age.Round(time.Second), s.ttl())
	}
	raw, err := os.ReadFile(sidecarPath)
	if err != nil {
		return "", fmt.Errorf("no saved plan %s: call the plan tool first", id)
	}
	var saved savedFlags
	if err := json.Unmarshal(raw, &saved); err != nil {
		return "", fmt.Errorf("saved plan %s is unreadable: %w", id, err)
	}

	claim := filepath.Join(dir, id+".running")
	f, err := os.OpenFile(claim, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("plan %s is being applied already: call the plan tool first", id)
	}
	_ = f.Close()
	defer func() { _ = os.Remove(claim) }()
	// Another server may have spent the plan between the checks above and
	// the claim.
	if _, err := os.Stat(sidecarPath); err != nil {
		return "", fmt.Errorf("no saved plan %s: it was applied already; call the plan tool first", id)
	}
	if _, err := os.Stat(file); err != nil {
		return "", fmt.Errorf("no saved plan %s: call the plan tool first", id)
	}

	args := s.applyArgs(saved.Flags, file)
	text, err := s.Exec(args)
	refused := err != nil && (errors.Is(err, plan.ErrCancelled) || s.Refused != nil && s.Refused(err))
	if err != nil && s.Cancelled != nil {
		if mapped := s.Cancelled(err, args); mapped != nil && mapped.Error() != err.Error() {
			refused, err = true, mapped
		}
	}
	if !refused {
		_ = os.Remove(file)
		_ = os.Remove(sidecarPath)
	}
	return text, err
}

// applyArgs is the apply command line for the plan file.
func (s *Server) applyArgs(flags []string, file string) []string {
	args := append([]string{}, s.ApplyCmd...)
	if len(args) == 0 {
		args = []string{"apply"}
	}
	if s.ApplyFlag != "" {
		return append(append(args, "-"+s.ApplyFlag+"="+file), flags...)
	}
	return append(append(args, flags...), file)
}

// prune removes plan files last written before cutoff, so the plans directory
// does not grow forever.
func prune(dir string, cutoff time.Time) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".plan") && !strings.HasSuffix(name, ".flags.json") &&
			!strings.HasSuffix(name, ".running") && !strings.HasSuffix(name, ".tmp") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func withoutJSON(args []string) []string {
	var out []string
	for _, a := range args {
		if a != "-json" {
			out = append(out, a)
		}
	}
	return out
}
