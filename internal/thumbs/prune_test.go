package thumbs

import (
	"piphotos/internal/testutil"
	"testing"
)

func TestExpireMatchingOnly(t *testing.T) {
	f := newFixture(t)
	p := f.add(t, "preview.jpg", testutil.JPEG(t, testutil.Landscape(32, 16), 0, ""))
	for _, size := range []Size{Small, Large} {
		if err := f.svc.Generate(p, size); err != nil {
			t.Fatal(err)
		}
	}
	other := *p
	other.Size++
	if err := f.svc.Expire(&other); err != nil {
		t.Fatal(err)
	}
	if !f.svc.Ready(p, Small) || !f.svc.Ready(p, Large) {
		t.Fatal("removed unrelated preview")
	}
	if err := f.svc.Expire(p); err != nil {
		t.Fatal(err)
	}
	if f.svc.Ready(p, Small) || f.svc.Ready(p, Large) {
		t.Fatal("expired preview remains")
	}
	if err := f.svc.Expire(p); err != nil {
		t.Fatal(err)
	}
}
