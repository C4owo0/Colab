package credstore

import "errors"

var ErrNotFound = errors.New("credential not found")

// Store abstracts secure secret persistence (Windows Credential Manager or local file fallback).
type Store interface {
	Load(target string) ([]byte, error)
	Save(target string, secret []byte) error
	Delete(target string) error
	BackendName() string
}
