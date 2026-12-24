// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"syscall"
	"time"
)

func poolWaitFlag(fs *flag.FlagSet, wait *time.Duration) {
	*wait = 30 * time.Second
	fs.Func("wait", "seconds or duration", func(raw string) error {
		if _, err := strconv.ParseUint(raw, 10, 64); err == nil {
			raw += "s"
		}
		d, err := time.ParseDuration(raw)
		if err != nil || d < 0 {
			return errors.New("invalid wait")
		}
		*wait = d
		return nil
	})
}

var errFull = errors.New("no available pool capacity")

type workerView struct {
	slot
	Capacity, Tasks, Worktrees int
}

func (s *poolState) view(w slot) workerView {
	v := workerView{slot: w, Capacity: s.Capacity[w.ID]}
	if v.Capacity == 0 {
		v.Capacity = 3
	}
	for _, l := range s.Active {
		if l.ID == w.ID || w.Alias == l.Alias || w.Workspace == l.Workspace {
			n := len(l.trees())
			if l.Managed {
				v.Tasks += n
			} else {
				v.Tasks++
			}
			v.Worktrees += n
		}
	}
	return v
}

// Minimize distinct overlapping origins first, then live work. Cache hints
// break ties only; poolGit always verifies the clone and fetches the branch.
func (s *poolState) maxCapacity(slots []slot) int {
	max := 0
	for _, w := range slots {
		if !s.enrolled(w) || (w.Status != "running" && w.Status != "stopped") || infraWorkspace(w.Workspace) {
			continue
		}
		cap := s.Capacity[w.ID]
		if cap == 0 {
			cap = 3
		}
		if cap > max {
			max = cap
		}
	}
	return max
}

func (s *poolState) reserve(slots []slot, l lease) (lease, error) {
	if _, ok := s.Active[l.Task]; ok {
		return lease{}, fmt.Errorf("task already leased: %s", l.Task)
	}
	need := 1
	if l.Managed {
		need = len(l.trees())
		if need < 1 {
			need = 1
		}
		if need > s.maxCapacity(slots) {
			return lease{}, fmt.Errorf("impossible pool group")
		}
	}
	var best []int
	for _, w := range slots {
		if !s.enrolled(w) || (w.Status != "running" && w.Status != "stopped") || infraWorkspace(w.Workspace) {
			continue
		}
		v := s.view(w)
		if v.Tasks+need > v.Capacity {
			continue
		}
		starting := false
		used := map[string]bool{}
		affinity := 1
		for _, other := range s.Active {
			if other.ID == w.ID {
				if other.Phase == "preparing" {
					starting = true
				}
				for _, t := range other.trees() {
					used[t.Origin] = true
				}
				if l.Managed && other.ConversationID == l.ConversationID {
					affinity = 0
				}
			}
		}
		// Do not issue competing starts from concurrent stopped snapshots.
		if w.Status == "stopped" && starting {
			continue
		}
		overlap, warm, cold := 0, 0, 0
		for _, t := range l.trees() {
			if used[t.Origin] {
				overlap++
			}
			if s.Cached[w.ID][t.Origin] || s.Warm[w.ID] == t.Origin {
				warm++
			}
		}
		if w.Status != "running" {
			cold = 1
		}
		score := []int{overlap, v.Worktrees, v.Tasks, -warm, cold}
		if l.Managed {
			score = []int{affinity, overlap, v.Worktrees, v.Tasks, -warm, cold}
		}
		if best == nil || slices.Compare(score, best) < 0 {
			best = score
			l.Alias, l.Workspace, l.ID = w.Alias, w.Workspace, w.ID
		}
	}
	if best == nil {
		return lease{}, errFull
	}
	s.Active[l.Task] = l
	return l, nil
}

// A waiter holds its own task lock for the lifetime of the command. Probe
// only the head, never block under the state lock, and never expire a lease.
func (s *poolState) pruneQueue(path string) error {
	for len(s.Queue) > 0 {
		task := s.Queue[0]
		if !slug.MatchString(task) {
			return errors.New("invalid pool queue")
		}
		f, err := os.OpenFile(path+"."+task+".lock", os.O_RDWR, 0)
		if err == nil {
			err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil
			}
		}
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		s.Queue = s.Queue[1:]
	}
	return nil
}

func (s *poolState) dequeue(task string) {
	s.Queue = slices.DeleteFunc(s.Queue, func(k string) bool { return k == task })
}

// Only reservation and queue mutations run under the global lock. Keep a
// bounded wait, recheck membership and mappings each pass and allow cancellation.
func (a *App) admit(ctx context.Context, path, task string, slots []slot, wait time.Duration, attempt func(*poolState, []slot) error) (err error) {
	if wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, wait)
		defer cancel()
	}
	queued := false
	defer func() {
		if queued {
			err = errors.Join(err, poolTxn(path, func(s *poolState) error { s.dequeue(task); return nil }))
		}
	}()
	for {
		blocked := false
		err = poolTxn(path, func(s *poolState) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !queued {
				s.dequeue(task)
			}
			if e := s.pruneQueue(path); e != nil {
				return e
			}
			e := attempt(s, slots)
			if errors.Is(e, errFull) && wait > 0 && len(slots) > 0 {
				blocked = true
				if queued {
					return poolReadOnly
				}
				s.Queue = append(s.Queue, task)
				return nil
			}
			if e == nil {
				s.dequeue(task)
			}
			return e
		})
		if err != nil {
			return err
		}
		queued = blocked
		if !blocked {
			return nil
		}
		// Only the head polls Coder. Others wait on the shared queue.
		for {
			select {
			case <-ctx.Done():
				return fmt.Errorf("waiting for pool capacity: %w", ctx.Err())
			case <-time.After(500 * time.Millisecond):
			}
			ready := false
			if err = poolTxn(path, func(s *poolState) error {
				if e := s.pruneQueue(path); e != nil {
					return e
				}
				if !slices.Contains(s.Queue, task) {
					return errors.New("queue entry lost")
				}
				ready = s.Queue[0] == task
				return poolReadOnly
			}); err != nil {
				return err
			}
			if ready {
				break
			}
		}
		slots, err = a.slots(ctx)
		if err != nil {
			return err
		}
	}
}
