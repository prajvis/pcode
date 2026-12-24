// SPDX-License-Identifier: Apache-2.0
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

var basePattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_./-]*$`)

func validBase(b string) bool {
	if !basePattern.MatchString(b) || strings.Contains(b, "..") || strings.HasSuffix(b, ".") || b == "HEAD" {
		return false
	}
	for _, part := range strings.Split(b, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func validPin(pin string) bool {
	if len(pin) != 40 && len(pin) != 64 {
		return false
	}
	for _, c := range pin {
		if c < '0' || c > '9' && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func branches(trees []checkout) []string {
	var result []string
	for _, tree := range trees {
		result = append(result, tree.Branch)
	}
	return result
}
func fingerprint(l lease) string {
	l.FailedRecovery = ""
	data, _ := json.Marshal(l)
	return tokenHash(string(data))[:24]
}

// The caller holds the task lock across preview/check/removal. A heartbeat or
// replacement since preview invalidates confirmation, even for the same slug.
func (a *App) recoverLease(ctx context.Context, path, task, owner, confirm string, stopped, force, approved bool) error {
	var l lease
	if err := poolTxn(path, func(s *poolState) error {
		l = s.Active[task]
		if l.Task != task || l.ID == "" || (!l.Managed && l.TokenHash == "") || (l.Managed && !conversationID.MatchString(l.ConversationID)) || !s.enrolled(slot{Alias: l.Alias, Workspace: l.Workspace, ID: l.ID}) {
			return errors.New("unknown lease or changed membership")
		}
		switch l.Phase {
		case "active", "preparing", "releasing":
		default:
			return errors.New("unknown lease phase")
		}
		suffix := regexp.MustCompile(`^[A-Z2-7]{10}$`)
		seenBranch, seenPath := map[string]bool{}, map[string]bool{}
		for _, w := range l.trees() {
			name := strings.TrimPrefix(w.Branch, "pool/")
			prefix := w.Repo + "-" + task + "-"
			if validateOrigin(w.Repo, w.Origin) != nil || (w.Base != "" && !validBase(w.Base)) || (w.Pin != "" && !validPin(w.Pin)) ||
				!strings.HasPrefix(name, prefix) || !suffix.MatchString(strings.TrimPrefix(name, prefix)) ||
				w.Branch != "pool/"+name || w.Path != "/home/coder/wt/"+name ||
				len(w.Path) == 0 || len(w.Path) > 4096 || len(w.Branch) > 255 ||
				seenBranch[w.Branch] || seenPath[w.Path] {
				return errors.New("unexpected checkout identity")
			}
			seenBranch[w.Branch], seenPath[w.Path] = true, true
		}
		return poolReadOnly
	}); err != nil {
		return err
	}
	var affected, keep []checkout
	for _, t := range l.trees() {
		if len(l.Pending) == 0 || slices.Contains(l.Pending, t.Branch) {
			affected = append(affected, t)
		} else {
			keep = append(keep, t)
		}
	}
	if len(l.Pending) > 0 && (len(affected) != len(l.Pending) || l.Phase == "active") {
		return errors.New("invalid recovery scope")
	}
	fp := fingerprint(l)
	if confirm == "" && !stopped && !force && !approved {
		return json.NewEncoder(a.out()).Encode(map[string]any{"lease": l.public(), "fingerprint": fp, "minimumIdle": "0s", "affected": branches(affected), "forceEligible": l.FailedRecovery == fp})
	}
	if owner != l.ConversationID || owner == "" {
		return errors.New("recovery requires the owning conversation")
	}
	if !stopped || confirm != "" && confirm != fp {
		return errors.New("requires --writers-stopped and unchanged reservation")
	}
	target := l
	target.Worktrees = affected
	target.recovering = l.Phase == "preparing"
	if force || approved {
		if !force || !approved || confirm != fp || l.FailedRecovery != fp {
			return errors.New("force requires failed safe recovery, explicit user approval, --force --owner-approved --confirm FINGERPRINT and --writers-stopped")
		}
	} else if err := a.cleanup(ctx, target); err != nil {
		if ctx.Err() != nil {
			return err
		}
		record := poolTxn(path, func(s *poolState) error {
			cur := s.Active[task]
			if fingerprint(cur) != fp {
				return errors.New("reservation changed")
			}
			cur.FailedRecovery = fp
			s.Active[task] = cur
			return nil
		})
		return errors.Join(fmt.Errorf("safe recovery failed; reservation retained (%s); fix and retry, or ask the user before force recovery: %w", fp, err), record)
	}
	if err := poolTxn(path, func(s *poolState) error {
		cur := s.Active[task]
		if fingerprint(cur) != fp || force && cur.FailedRecovery != fp {
			return errors.New("reservation changed")
		}
		if len(keep) == 0 {
			delete(s.Active, task)
			if l.Managed {
				s.dropManaged(task)
			}
			return nil
		}
		for _, t := range affected {
			if l.Managed {
				delete(s.Bindings, bindKey(owner, t.Alias))
			}
		}
		cur.Worktrees = keep
		cur.Pending = nil
		cur.FailedRecovery = ""
		cur.Phase = "active"
		cur.Heartbeat = time.Now().UTC()
		first := keep[0]
		cur.Repo, cur.Origin, cur.Path, cur.Branch = first.Repo, first.Origin, first.Path, first.Branch
		s.Active[task] = cur
		return nil
	}); err != nil {
		return err
	}
	return json.NewEncoder(a.out()).Encode(map[string]any{"task": task, "detachedWithoutCleanup": force, "affected": target.public().Worktrees, "remaining": len(keep)})
}
