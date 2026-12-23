package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDrivePowerEndpoint(t *testing.T) {
	srv := &Server{}
	h := srv.Handler()

	// Unwired DrivePower returns empty array.
	req := httptest.NewRequest(http.MethodGet, "/api/drives/power", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got struct {
		Drives []DrivePowerStatus `json:"drives"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Drives) != 0 {
		t.Fatalf("expected 0 drives, got %+v", got.Drives)
	}

	// Wired DrivePower returns live states with no-store caching.
	srv.DrivePower = func() []DrivePowerStatus {
		return []DrivePowerStatus{
			{Name: "nas_disk1", State: "awake"},
			{Name: "nas_disk2", State: "sleeping"},
		}
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/drives/power", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Drives) != 2 || got.Drives[0].Name != "nas_disk1" || got.Drives[0].State != "awake" || got.Drives[1].Name != "nas_disk2" || got.Drives[1].State != "sleeping" {
		t.Fatalf("unexpected drives: %+v", got.Drives)
	}
}
