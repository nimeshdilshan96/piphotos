package thumbs

import (
	"context"
	"time"

	"piphotos/internal/library"
)

// ForegroundBusy includes requests already taken off the high-priority queue.
func (s *Service) ForegroundBusy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busyLocked()
}

// BackgroundWait submits at most one low priority decode to the same worker
// pool as gallery requests. A false result without an error means defer.
func (s *Service) BackgroundWait(ctx context.Context, p *library.Photo) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.BackgroundReady(p) {
		return true, nil
	}
	j := job{p, Small}
	key := j.key()
	ch := make(chan struct{})
	s.mu.Lock()
	if s.closed || s.busyLocked() {
		s.mu.Unlock()
		return false, nil
	}
	s.waiters[key] = append(s.waiters[key], ch)
	queued := s.inflight[key]
	if !queued {
		for _, q := range s.low {
			if q.key() == key {
				queued = true
				break
			}
		}
	}
	if !queued {
		s.low = append(s.low, j)
		s.cond.Signal()
	}
	s.mu.Unlock()
	defer s.unsubscribe(key, ch)
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-ch:
		return s.BackgroundReady(p), nil
	}
}

// BackgroundReady bypasses the in-memory cache during reconciliation so a
// deleted or stale preview can be regenerated without restarting the server.
func (s *Service) BackgroundReady(p *library.Photo) bool {
	path := s.Path(p, Small)
	stamp, err := readStamp(path)
	if err == nil && stamp == PreviewStamp(p, Small) {
		return true
	}
	s.mu.Lock()
	delete(s.known, path)
	s.mu.Unlock()
	return false
}

// BeginMedia keeps background work out of a burst of gallery requests, even
// when every requested image is already cached and no decode is queued.
func (s *Service) BeginMedia() func() {
	s.mu.Lock()
	s.mediaRequests++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.mediaRequests--
		s.quietUntil = time.Now().Add(2 * time.Second)
		s.mu.Unlock()
	}
}

func (s *Service) busyLocked() bool {
	return len(s.high) > 0 || s.foreground != 0 || s.mediaRequests > 0 || time.Now().Before(s.quietUntil)
}
