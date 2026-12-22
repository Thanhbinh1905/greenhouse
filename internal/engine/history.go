package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/Thanhbinh1905/greenhouse/internal/runner"
)

const historyLimit = 512
const historyBytes = 256 * 1024 * 1024

type pushRecord struct {
	At       string    `json:"at"`
	Worktree string    `json:"worktree"`
	Reuse    PullReuse `json:"reuse"`
}

type pushIndex map[string]pushRecord

func recordPush(s *Store, r *Run) {
	reuse := pushedPullRequest(r)
	if reuse == nil {
		return
	}
	key, at := pushKey(r.Submitted, r.Pipeline.Plan), settledOrder(r)
	if s.Pushes[key].At <= at {
		s.Pushes[key] = pushRecord{At: at, Worktree: r.Submitted.Worktree, Reuse: *reuse}
	}
}

func expirePushes(s *Store, now time.Time) {
	for key, push := range s.Pushes {
		at, err := time.Parse(time.RFC3339Nano, push.At)
		if err == nil && now.After(at.Add(diagnosticRetention)) && removed(push.Worktree) {
			delete(s.Pushes, key)
		}
	}
}

func expiredRemovedDecision(r *Run, now time.Time) bool {
	if r == nil || r.Status != "needs-decision" || !worktreeRemoved(r.Submitted) || ownedWork(r).Owned {
		return false
	}
	started, err := time.Parse(time.RFC3339Nano, r.StartedAt)
	return err == nil && !now.Before(started.Add(diagnosticRetention))
}

func historyPath(home, kind, id string) string {
	return filepath.Join(home, "history", kind, Digest(id)+".json")
}

func archive(home, kind, id string, value any) error {
	return archiveWithWriter(home, kind, id, value, runner.WriteFileDurably)
}

func archiveWithWriter(home, kind, id string, value any, write func(string, []byte) error) error {
	path := historyPath(home, kind, id)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return write(path, data)
}

func historyGarbage(home, kind string, limit int) ([]string, error) {
	dir := filepath.Join(home, "history", kind)
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files := make([]os.FileInfo, 0, len(entries))
	var size int64
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			continue
		}
		files = append(files, info)
		size += info.Size()
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].ModTime().Equal(files[j].ModTime()) {
			return files[i].Name() < files[j].Name()
		}
		return files[i].ModTime().Before(files[j].ModTime())
	})
	var garbage []string
	for len(files) > limit || size > historyBytes {
		oldest := files[0]
		garbage = append(garbage, filepath.Join(dir, oldest.Name()))
		size -= oldest.Size()
		files = files[1:]
	}
	return garbage, nil
}

func compactHistory(home string, s *Store, write func(string, []byte) error) ([]string, error) {
	if s.RunIndex == nil {
		s.RunIndex = map[string]bool{}
	}
	if s.ReceiptIndex == nil {
		s.ReceiptIndex = map[string]string{}
	}
	if s.Pushes == nil {
		s.Pushes = pushIndex{}
		for id := range s.RunIndex {
			if r, err := historicalRun(s, id); err == nil && r != nil {
				recordPush(s, r)
			}
		}
	}
	expirePushes(s, time.Now())
	slots := slotOwners(s)
	ids := make([]string, 0, len(s.Runs))
	for id := range s.Runs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := settledOrder(s.Runs[ids[i]]), settledOrder(s.Runs[ids[j]])
		return a < b || a == b && ids[i] < ids[j]
	})
	for _, id := range ids {
		r := s.Runs[id]
		archiveDecision := expiredRemovedDecision(r, time.Now())
		if r == nil || slots[id] && !archiveDecision || hasDurableLease(home, r) || !hostReplaceable(r) {
			continue
		}
		if err := archiveWithWriter(home, "runs", id, r, write); err != nil {
			return nil, err
		}
		if archiveDecision {
			started, err := time.Parse(time.RFC3339Nano, r.StartedAt)
			if err == nil {
				recordDiagnosticRetention(s, id, r, started)
			}
		} else if at := diagnosticsSettledAt(r); !at.IsZero() && diagnosticsExpired(r, time.Now()) {
			recordDiagnosticRetention(s, id, r, at)
		}
		recordPush(s, r)
		s.RunIndex[id] = true
		delete(s.Runs, id)
		if archiveDecision {
			for slot, owner := range s.Slots {
				if owner == id {
					delete(s.Slots, slot)
				}
			}
		}
	}
	ids = ids[:0]
	for id := range s.Receipts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := archiveWithWriter(home, "receipts", id, s.Receipts[id], write); err != nil {
			return nil, err
		}
		s.ReceiptIndex[id] = s.Receipts[id].Digest
		delete(s.Receipts, id)
	}
	limit := s.historyLimit
	if limit == 0 {
		limit = historyLimit
	}
	var garbage []string
	for _, kind := range []string{"runs", "receipts"} {
		paths, err := historyGarbage(home, kind, limit)
		if err != nil {
			return nil, err
		}
		garbage = append(garbage, paths...)
	}
	pruned := map[string]bool{}
	for _, path := range garbage {
		pruned[path] = true
	}
	for id := range s.RunIndex {
		path := historyPath(home, "runs", id)
		if pruned[path] {
			delete(s.RunIndex, id)
			continue
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			delete(s.RunIndex, id)
		} else if err != nil {
			return nil, err
		}
	}
	for id := range s.ReceiptIndex {
		path := historyPath(home, "receipts", id)
		if pruned[path] {
			delete(s.ReceiptIndex, id)
			continue
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			delete(s.ReceiptIndex, id)
		} else if err != nil {
			return nil, err
		}
	}
	return garbage, nil
}

func historicalRun(s *Store, id string) (*Run, error) {
	if r := s.Runs[id]; r != nil {
		return r, nil
	}
	if !s.RunIndex[id] || s.home == "" {
		return nil, nil
	}
	data, err := os.ReadFile(historyPath(s.home, "runs", id))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Run
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	if r.ID != id || len(r.Configs) == 0 {
		return nil, fmt.Errorf("invalid historical run")
	}
	return &r, nil
}

func historicalReceipt(s *Store, id string) (Receipt, bool, error) {
	if r, ok := s.Receipts[id]; ok {
		return r, true, nil
	}
	if _, committed := s.ReceiptIndex[id]; !committed || s.home == "" || id == "" {
		return Receipt{}, false, nil
	}
	data, err := os.ReadFile(historyPath(s.home, "receipts", id))
	if os.IsNotExist(err) {
		return Receipt{}, false, fmt.Errorf("action receipt data was pruned; inspect the current run before retrying")
	}
	if err != nil {
		return Receipt{}, false, err
	}
	var receipt Receipt
	err = json.Unmarshal(data, &receipt)
	if err == nil && receipt.Digest != s.ReceiptIndex[id] {
		return Receipt{}, false, fmt.Errorf("action receipt digest mismatch")
	}
	return receipt, err == nil, err
}

func hasDurableLease(home string, r *Run) bool {
	for held, epoch := range leasesOf(r) {
		lease, err := readLease(r.Submitted.Repository, held.ref)
		if err != nil || lease != nil && lease.Home == home && lease.Epoch == epoch {
			return true
		}
	}
	return false
}
