//go:build !windows

package credstore

import (
	"os"
	"path/filepath"
)

func NewDefaultStore(fileFallback string) Store {
	if fileFallback != "" {
		return NewFileStore(fileFallback)
	}
	home, _ := os.UserHomeDir()
	return NewFileStore(filepath.Join(home, ".config", "media-vault", "token.json"))
}
