package plan

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/zoolcoder/toolshell/fsutil"
)

// A Saved plan is what was reviewed, written down. It records intent rather
// than closures: on apply the tool re-plans from the same config and refuses
// unless the fresh plan is identical, so a world that moved in between fails
// loudly instead of quietly running something nobody saw.
type Saved struct {
	Version int `json:"version"`
	// Targets is the selection the plan was made with; empty means every
	// target.
	Targets []string      `json:"targets,omitempty"`
	Actions []SavedAction `json:"actions"`
}

// SavedAction is one line of a reviewed plan.
type SavedAction struct {
	Op       string `json:"op"`
	Target   string `json:"target"`
	Resource string `json:"resource"`
	Detail   string `json:"detail"`
	Digest   string `json:"digest,omitempty"`
	// Destructive counts too: an update that turns into an overwrite of an
	// outside edit was not what the reviewer saw.
	Destructive bool `json:"destructive,omitempty"`
}

// SavedVersion is the saved-plan format this package writes and reads.
const SavedVersion = 1

// Snapshot is the plan as reviewed, made for the given targets.
func (p Plan) Snapshot(targets []string) Saved {
	return Saved{Version: SavedVersion, Targets: targets, Actions: p.savedActions()}
}

func (p Plan) savedActions() []SavedAction {
	out := make([]SavedAction, 0, len(p.Actions))
	for _, a := range p.sorted() {
		out = append(out, SavedAction{Op: string(a.Op), Target: a.Target, Resource: a.Resource, Detail: a.Detail,
			Digest: a.Digest, Destructive: a.Destructive})
	}
	return out
}

// Write writes the saved plan as indented JSON.
func (s Saved) Write(w io.Writer) error { return WriteIndented(w, s) }

// Save writes the plan, made for the given targets, to path for a later
// apply. The write is atomic and the file is 0600, since a plan names paths
// and resources: a failed save leaves any earlier plan at path whole.
func (p Plan) Save(path string, targets []string) error {
	if err := p.Validate(); err != nil {
		return fmt.Errorf("save plan: %w", err)
	}
	var b bytes.Buffer
	if err := p.Snapshot(targets).Write(&b); err != nil {
		return fmt.Errorf("save plan: %w", err)
	}
	if err := fsutil.WriteFile(path, b.Bytes(), 0o600); err != nil {
		return fmt.Errorf("save plan: %w", err)
	}
	return nil
}

// LoadSaved reads a plan written by Save. Anything after the plan is an
// error, so a file two writers appended to is not half-read.
func LoadSaved(r io.Reader) (Saved, error) {
	var s Saved
	dec := json.NewDecoder(r)
	if err := dec.Decode(&s); err != nil {
		return Saved{}, fmt.Errorf("read saved plan: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Saved{}, errors.New("read saved plan: unexpected data after the plan")
	}
	if s.Version != SavedVersion {
		return Saved{}, fmt.Errorf("saved plan is version %d, this build writes version %d", s.Version, SavedVersion)
	}
	return s, nil
}

// ReadSaved reads the plan Save wrote to path.
func ReadSaved(path string) (Saved, error) {
	f, err := os.Open(path)
	if err != nil {
		return Saved{}, fmt.Errorf("read saved plan: %w", err)
	}
	defer func() { _ = f.Close() }()
	return LoadSaved(f)
}

// Scope is the selection an apply of this plan runs with: the plan's own when
// none is given. A different selection is an error, because the fresh plan
// would then be compared with one nobody reviewed.
func (s Saved) Scope(given []string) ([]string, error) {
	if len(given) == 0 {
		return s.Targets, nil
	}
	if !slices.Equal(given, s.Targets) {
		return nil, fmt.Errorf("this plan was saved for %v; apply it with the same selection, or none", s.Targets)
	}
	return given, nil
}

// Matches reports whether a fresh plan is the one that was reviewed. Every
// field counts, the detail included: it says why, and a reviewer who approved
// one reason did not approve another.
func (s Saved) Matches(fresh Plan) error {
	now := fresh.savedActions()
	if len(now) != len(s.Actions) {
		return fmt.Errorf("the live state changed since this plan was saved: it had %d action(s), there are now %d; re-run plan",
			len(s.Actions), len(now))
	}
	for i := range now {
		if now[i] == s.Actions[i] {
			continue
		}
		if err := digestGap(s.Actions[i], now[i]); err != nil {
			return err
		}
		if s.Actions[i].Destructive != now[i].Destructive {
			return fmt.Errorf("the live state changed since this plan was saved: %s %s now overwrites what the tool did not write; re-run plan",
				Line(now[i].Target), Line(now[i].Resource))
		}
		if describe(s.Actions[i]) == describe(now[i]) {
			return fmt.Errorf("the live state changed since this plan was saved: the content of %s %s changed; re-run plan",
				Line(now[i].Target), Line(now[i].Resource))
		}
		return fmt.Errorf("the live state changed since this plan was saved.\n  reviewed: %s\n  now:      %s\nre-run plan",
			describe(s.Actions[i]), describe(now[i]))
	}
	return nil
}

// digestGap explains a mismatch that only a missing digest causes: a plan
// saved without one, or content that cannot be read now.
func digestGap(saved, now SavedAction) error {
	sameRest := saved
	sameRest.Digest = now.Digest
	if sameRest != now {
		return nil
	}
	switch {
	case saved.Digest == "":
		return errors.New("this plan was saved without content digests; re-run plan")
	case now.Digest == "":
		return fmt.Errorf("the content of %s %s could not be read; re-run plan", Line(now.Target), Line(now.Resource))
	}
	return nil
}

func describe(a SavedAction) string {
	return strings.TrimSpace(fmt.Sprintf("%s %s %s: %s", Line(a.Op), Line(a.Target), Line(a.Resource), Line(a.Detail)))
}
