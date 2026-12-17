package thumbs

import (
	"context"
	"os"
	"testing"
	"time"

	"piphotos/internal/testutil"
)

func TestBackgroundYieldsAndSharesQueue(t *testing.T) {
	f := newFixture(t)
	p := f.add(t, "preview.jpg", testutil.JPEG(t, testutil.Landscape(32, 16), 0, ""))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	f.svc.Request(p, Large)
	if !f.svc.ForegroundBusy() {
		t.Fatal("queued request should take priority")
	}
	if ok, err := f.svc.BackgroundWait(ctx, p); ok || err != nil || f.svc.Pending() != 1 {
		t.Fatalf("expected deferral, got %v %v", ok, err)
	}
	f.svc.Start(ctx)
	if !f.svc.Wait(ctx, p, Large) {
		t.Fatal("foreground request failed")
	}
	if ok, err := f.svc.BackgroundWait(ctx, p); !ok || err != nil {
		t.Fatalf("cached small preview unavailable: %v", err)
	}
	q := f.add(t, "second.jpg", testutil.JPEG(t, testutil.Landscape(32, 16), 0, ""))
	if ok, err := f.svc.BackgroundWait(ctx, q); !ok || err != nil {
		t.Fatalf("background decode failed: %v", err)
	}
	if err := os.Remove(f.svc.Path(q, Small)); err != nil {
		t.Fatal(err)
	}
	if f.svc.BackgroundReady(q) || f.svc.Ready(q, Small) {
		t.Fatal("deleted preview considered ready")
	}
	if ok, err := f.svc.BackgroundWait(ctx, q); !ok || err != nil {
		t.Fatal("preview not repaired")
	}
	cancel()
	if _, err := f.svc.BackgroundWait(ctx, p); err != context.Canceled {
		t.Fatal("expected cancellation")
	}
}

func TestCachedMediaDefersBackgroundWork(t *testing.T) {
	f := newFixture(t)
	end := f.svc.BeginMedia()
	f.svc.BeginMedia()()
	if !f.svc.ForegroundBusy() {
		t.Fatal("overlapping media requests lost")
	}
	end()
	if !f.svc.ForegroundBusy() {
		t.Fatal("no quiet period between gallery requests")
	}
	f.svc.mu.Lock()
	f.svc.quietUntil = time.Now().Add(-time.Second)
	f.svc.mu.Unlock()
	if f.svc.ForegroundBusy() {
		t.Fatal("worker never resumed")
	}
}
