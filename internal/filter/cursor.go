package filter

import "sync"

// SkippedTracker tracks message UIDs left in place on the source mailbox
// (ActionSkip) scoped by the mailbox's IMAP UIDVALIDITY.
// When UIDVALIDITY changes (for example, mailbox recreation), tracked UIDs
// are automatically invalidated.
type SkippedTracker struct {
	mu          sync.Mutex
	uidValidity uint32
	uids        map[uint32]struct{}
}

// NewSkippedTracker creates an empty UIDVALIDITY-aware skipped UID tracker.
func NewSkippedTracker() *SkippedTracker {
	return &SkippedTracker{
		uids: make(map[uint32]struct{}),
	}
}

// SyncValidity updates the active UIDVALIDITY, clearing previously recorded
// UIDs if the server reports a different non-zero UIDVALIDITY.
func (t *SkippedTracker) SyncValidity(uidValidity uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if uidValidity != 0 && t.uidValidity != 0 && t.uidValidity != uidValidity {
		clear(t.uids)
	}
	if uidValidity != 0 {
		t.uidValidity = uidValidity
	}
}

// Reset clears all tracked UIDs (used when the source mailbox becomes empty).
func (t *SkippedTracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	clear(t.uids)
}

// MarkSkipped records one or more UIDs as intentionally skipped in place.
func (t *SkippedTracker) MarkSkipped(uids ...uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, uid := range uids {
		if uid > 0 {
			t.uids[uid] = struct{}{}
		}
	}
}

// FilterUnseen returns a slice of candidate UIDs excluding those already
// marked skipped. If pruneMissing is true (e.g. candidate UIDs represent
// all undeleted messages in the mailbox), any tracked UID no longer present
// on the server is pruned to bound memory usage.
func (t *SkippedTracker) FilterUnseen(candidates []uint32, pruneMissing bool) []uint32 {
	t.mu.Lock()
	defer t.mu.Unlock()

	if len(t.uids) == 0 {
		out := make([]uint32, len(candidates))
		copy(out, candidates)
		return out
	}

	if pruneMissing {
		present := make(map[uint32]struct{}, len(candidates))
		for _, uid := range candidates {
			present[uid] = struct{}{}
		}
		for uid := range t.uids {
			if _, ok := present[uid]; !ok {
				delete(t.uids, uid)
			}
		}
	}

	out := make([]uint32, 0, len(candidates))
	for _, uid := range candidates {
		if _, skipped := t.uids[uid]; !skipped {
			out = append(out, uid)
		}
	}
	return out
}

// Len returns the number of currently tracked skipped UIDs.
func (t *SkippedTracker) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.uids)
}
