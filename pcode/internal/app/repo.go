// SPDX-License-Identifier: Apache-2.0

package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

const repoUsage = `pcode repo add <slug> <git@host:group/repo.git>
pcode repo list
pcode repo show <slug>
pcode repo remove <slug>

Register a trusted origin once for all pool workers. An identical add is safe to repeat.
Remove only forgets an idle mapping; it never deletes clones or worktrees.
Use pool acquire or pool add to check out a registered repo for a task.
`

func validateOrigin(name, url string) error {
	if !slug.MatchString(name) || name == "clusters" {
		return errors.New("invalid or reserved repository slug")
	}
	if !sshRepo.MatchString(url) || strings.Contains(url, "..") || strings.HasSuffix(strings.ToLower(url), "/clusters.git") {
		return fmt.Errorf("invalid SSH origin for %s; expected git@host:group/repo.git", name)
	}
	return nil
}

func readRepos(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var m map[string]string
	if json.Unmarshal(data, &m) != nil || m == nil {
		return nil, errors.New("invalid repository registry; refusing to overwrite")
	}
	for k, v := range m {
		if err := validateOrigin(k, v); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (a *App) repo(args []string) error {
	if len(args) == 0 || args[0] == "--help" {
		fmt.Fprint(a.out(), repoUsage)
		return nil
	}
	op := args[0]
	if len(args) != map[string]int{"add": 3, "remove": 2, "show": 2, "list": 1}[op] {
		return errors.New(repoUsage)
	}
	if err := a.Reg.Ensure(); err != nil {
		return err
	}
	path := a.Reg.Path + ".repos.json"
	// Use the same lock as reservation so removal can't race an acquire or add.
	return poolTxn(a.Reg.Path+".pool.json", func(s *poolState) error {
		repos, err := readRepos(path)
		if err != nil {
			return err
		}
		if op == "list" {
			if err = json.NewEncoder(a.out()).Encode(repos); err != nil {
				return err
			}
			return poolReadOnly
		}
		name := args[1]
		origin, exists := repos[name]
		switch op {
		case "add":
			url := args[2]
			if err := validateOrigin(name, url); err != nil {
				return err
			}
			if exists && origin != url {
				return fmt.Errorf("%s already maps to a different origin; use a new slug or remove the idle mapping first", name)
			}
			for k, v := range repos {
				if k != name && strings.EqualFold(v, url) {
					return fmt.Errorf("origin already registered as %s", k)
				}
			}
			if exists {
				fmt.Fprintln(a.out(), "already registered:", name)
				return poolReadOnly
			}
			repos[name] = url
		case "show", "remove":
			if !exists {
				return fmt.Errorf("unknown repo %q; use pcode repo add", name)
			}
			if op == "show" {
				fmt.Fprintln(a.out(), origin)
				return poolReadOnly
			}
			for _, l := range s.Active {
				for _, w := range l.trees() {
					if w.Repo == name || strings.EqualFold(w.Origin, origin) {
						return fmt.Errorf("repo in use by %s", l.Task)
					}
				}
			}
			delete(repos, name)
		}
		if err := atomicJSON(path, repos); err != nil {
			return err
		}
		fmt.Fprintln(a.out(), op, name)
		return poolReadOnly
	})
}
