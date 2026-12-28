package config

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"unicode/utf8"
)

const (
	tokenLength   = 24
	tokenAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
)

// NewToken returns a random operation token of about 142 bits.
func NewToken() string {
	token := make([]byte, tokenLength)
	limit := big.NewInt(int64(len(tokenAlphabet)))
	for index := range token {
		// rand.Int cannot fail with rand.Reader, which aborts the program
		// instead of returning weak randomness.
		choice, err := rand.Int(rand.Reader, limit)
		if err != nil {
			panic(err)
		}
		token[index] = tokenAlphabet[choice.Int64()]
	}
	return string(token)
}

// readEnvFile returns an empty text when there is no regular file to read.
func readEnvFile(path string) (string, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.Mode().IsRegular()) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", path, err)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("cannot read %s: the file is not UTF-8", path)
	}
	return string(data), nil
}

// writeEnvFile saves the text readable by its owner only.
func writeEnvFile(path, text string) error {
	// Editing a linked .env must not turn the link into a separate file.
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if err := replaceFile(path, text); err == nil {
		return nil
	}
	// A folder that forbids new files, or a file mounted on its own, can still
	// allow writing to the existing file.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := file.Chmod(0o600); err != nil {
		return err
	}
	if err := file.Truncate(0); err != nil {
		return err
	}
	if _, err := file.WriteString(text); err != nil {
		return err
	}
	return file.Close()
}

// replaceFile swaps the file in one step, so an interruption cannot leave a
// half-written .env behind.
func replaceFile(path, text string) error {
	// os.CreateTemp creates the file with mode 0600.
	temporary, err := os.CreateTemp(filepath.Dir(path), ".env-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	defer temporary.Close()
	if _, err := temporary.WriteString(text); err != nil {
		return err
	}
	if err := temporary.Sync(); err != nil {
		return err
	}
	if err := keepOwner(path, temporary); err != nil {
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}
