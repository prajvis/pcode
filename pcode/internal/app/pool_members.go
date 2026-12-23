// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/prajvis/pcode/pcode/internal/registry"
)

// Check membership again under the reservation lock: status lookup happens outside it.
func (s *poolState) enrolled(w slot) bool {
	m, ok := s.Members[w.Alias]
	return ok && w.ID != "" && m.ID == w.ID && m.Workspace == w.Workspace
}

func (a *App) membership(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	alias := fs.String("workspace", "", "pcode alias or new bare workspace name")
	var capacity int
	if args[0] == "register" {
		fs.IntVar(&capacity, "capacity", 0, "")
	}
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || *alias == "" {
		return fmt.Errorf("%s", poolUsage)
	}
	if args[0] == "register" {
		var invalid bool
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "capacity" && capacity < 1 {
				invalid = true
			}
		})
		if invalid {
			return fmt.Errorf("capacity must be positive")
		}
	}
	path := a.Reg.Path + ".pool.json"
	if args[0] == "unregister" {
		return poolTxn(path, func(s *poolState) error {
			m, ok := s.Members[*alias]
			if !ok {
				return fmt.Errorf("not registered: %s", *alias)
			}
			if s.busy(m) {
				return fmt.Errorf("workspace leased: %s", *alias)
			}
			delete(s.Members, *alias)
			delete(s.Warm, m.ID)
			delete(s.Capacity, m.ID)
			delete(s.Cached, m.ID)
			return nil
		})
	}
	if err := a.Reg.Ensure(); err != nil {
		return err
	}
	// An existing alias may reference owner/name. Never repoint it.
	resolve := func() (registry.Record, bool, error) {
		rows, err := a.Reg.List()
		if err != nil {
			return registry.Record{}, false, err
		}
		for _, r := range rows {
			if r.Alias == *alias {
				return r, false, nil
			}
		}
		return registry.Record{Alias: *alias, Workspace: *alias, Repo: "/home/coder", AICLI: "cursor"}, true, nil
	}
	r, _, err := resolve()
	if err != nil {
		return err
	}
	if r.Repo != "/home/coder" {
		return fmt.Errorf("pool alias must point to /home/coder")
	}
	if infraWorkspace(r.Workspace) {
		return fmt.Errorf("dedicated infra workspace; use the existing alias")
	}
	client, err := a.client()
	if err != nil {
		return err
	}
	status, ok := client.(poolStatus)
	if !ok {
		return fmt.Errorf("workspace status unavailable")
	}
	id, _, err := status.PoolStatus(ctx, r.Workspace)
	if err != nil {
		return err
	}
	if id == "" {
		return fmt.Errorf("missing workspace ID")
	}
	m := slot{Alias: r.Alias, Workspace: r.Workspace, ID: id}
	return poolTxn(path, func(s *poolState) error {
		current, create, err := resolve()
		if err != nil {
			return err
		}
		if current != r {
			return fmt.Errorf("alias changed during registration")
		}
		for _, old := range s.Members {
			if old != m && (old.ID == id || old.Alias == r.Alias || old.Workspace == r.Workspace) {
				return fmt.Errorf("conflicting membership: %s; unregister first", old.Alias)
			}
		}
		if s.busy(m) && !s.enrolled(m) {
			return fmt.Errorf("workspace leased")
		}
		if capacity > 0 {
			if capacity < s.view(m).Tasks {
				return fmt.Errorf("capacity below current task count")
			}
			s.Capacity[id] = capacity
		}
		if create {
			if s.aliasBound(r.Alias) {
				return fmt.Errorf("alias occupied")
			}
			for _, ref := range s.Refs {
				if ref.Alias == r.Alias {
					return fmt.Errorf("reference occupied")
				}
			}
			if err := a.Reg.Upsert(r); err != nil {
				return err
			}
		}
		s.Members[r.Alias] = m
		return nil
	})
}
