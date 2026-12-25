package credstore

import (
	"bytes"
	"errors"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFileStoreRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "token.json")
	s := NewFileStore(p)

	if _, err := s.Load("ignored"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	want := []byte(`{"refresh_token":"demo-secret"}`)
	if err := s.Save("ignored", want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := s.Load("ignored")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
	if err := s.Delete("ignored"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Load("ignored"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestWindowsCredentialManagerRoundTrip(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows only")
	}
	target := "MediaVault/UnitTest_TempCredential_9f81c2"
	s := NewDefaultStore("")
	t.Cleanup(func() { _ = s.Delete(target) })

	want := []byte(`{"access_token":"tok1","refresh_token":"ref1"}`)
	if err := s.Save(target, want); err != nil {
		t.Fatalf("WindowsStore Save: %v", err)
	}
	got, err := s.Load(target)
	if err != nil {
		t.Fatalf("WindowsStore Load: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("WindowsStore mismatch: got %q want %q", got, want)
	}
	if err := s.Delete(target); err != nil {
		t.Fatalf("WindowsStore Delete: %v", err)
	}
	if _, err := s.Load(target); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}
