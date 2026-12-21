package aggregator

import (
	"testing"
)

func TestStatePutGetDelete(t *testing.T) {
	s := newState()

	val := StateValue{Provider: "github", User: "alice"}

	// Put returns true the first time, false on duplicate.
	if !s.Put("state-1", val) {
		t.Fatal("expected Put to return true")
	}
	if s.Put("state-1", val) {
		t.Fatal("expected Put to return false on duplicate state")
	}

	got, ok := s.Get("state-1")
	if !ok {
		t.Fatal("expected state-1 to exist")
	}
	if got != val {
		t.Fatalf("expected %+v, got %+v", val, got)
	}

	// Missing key returns false.
	if _, ok := s.Get("nope"); ok {
		t.Fatal("expected no such key")
	}

	s.Delete("state-1")
	if _, ok := s.Get("state-1"); ok {
		t.Fatal("expected state-1 to be deleted")
	}
}

func TestRequestsLifecycle(t *testing.T) {
	r := newRequests()

	req := r.Create("req-1", "github", "alice")
	if req == nil {
		t.Fatal("expected created request")
	}
	if req.Status != StatusQueued {
		t.Fatalf("expected queued, got %s", req.Status)
	}

	got := r.Get("req-1")
	if got == nil || got.ID != "req-1" {
		t.Fatal("expected to retrieve req-1")
	}
	if r.Get("missing") != nil {
		t.Fatal("expected nil for missing request")
	}

	r.Update("req-1", func(x *Request) {
		x.Status = StatusInProgress
		x.Token = "tok"
	})
	got = r.Get("req-1")
	if got.Status != StatusInProgress || got.Token != "tok" {
		t.Fatalf("expected update applied, got %+v", got)
	}

	// Updating a missing request is a no-op (no panic).
	r.Update("missing", func(x *Request) { x.Status = StatusDone })
}

func TestCredentialName(t *testing.T) {
	if got := credentialName("github", "alice"); got != "github_alice" {
		t.Fatalf("expected github_alice, got %s", got)
	}
}
