// SPDX-License-Identifier: Apache-2.0
package app

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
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

func fingerprint(l lease) string {
	data, _ := json.Marshal(l)
	return tokenHash(string(data))[:24]
}

// The caller holds the task lock across preview/check/removal. A heartbeat or
// replacement since preview invalidates confirmation, even for the same slug.
func (a *App) recoverLease(ctx context.Context, path, task, owner, confirm string, stopped bool) error {
	var l lease
	if err := poolTxn(path, func(s *poolState) error {
		l = s.Active[task]
		if l.Task != task || l.ID == "" || l.TokenHash == "" || !s.enrolled(slot{Alias: l.Alias, Workspace: l.Workspace, ID: l.ID}) {
			return errors.New("unknown lease or changed membership")
		}
		switch l.Phase {
		case "active", "preparing", "releasing":
		default:
			return errors.New("unknown lease phase")
		}
		suffix := regexp.MustCompile(`^[A-Z2-7]{10}$`)
		for _, w := range l.trees() {
			name := strings.TrimPrefix(w.Branch, "pool/")
			prefix := w.Repo + "-" + task + "-"
			if validateOrigin(w.Repo, w.Origin) != nil || (w.Base != "" && !validBase(w.Base)) ||
				!strings.HasPrefix(name, prefix) || !suffix.MatchString(strings.TrimPrefix(name, prefix)) ||
				w.Branch != "pool/"+name || w.Path != "/home/coder/wt/"+name {
				return errors.New("unexpected checkout identity")
			}
		}
		return poolReadOnly
	}); err != nil {
		return err
	}
	if confirm == "" && !stopped {
		return json.NewEncoder(a.out()).Encode(map[string]any{"lease": l.public(), "fingerprint": fingerprint(l), "minimumIdle": "15m"})
	}
	// Unbound leases from older builds can still be recovered, never adopted.
	if l.ConversationID != "" && owner != l.ConversationID {
		return errors.New("recovery requires the owning conversation")
	}
	if !stopped || confirm != fingerprint(l) || l.Heartbeat.IsZero() || time.Since(l.Heartbeat) < 15*time.Minute {
		return errors.New("requires unchanged preview, at least 15m idle and --writers-stopped")
	}
	l.recovering = l.Phase == "preparing"
	if err := a.cleanup(ctx, l); err != nil {
		return err
	}
	return poolTxn(path, func(s *poolState) error {
		if fingerprint(s.Active[task]) != confirm {
			return errors.New("reservation changed")
		}
		delete(s.Active, task)
		return nil
	})
}
