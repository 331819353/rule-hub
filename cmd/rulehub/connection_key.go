package main

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
)

const connectionKeySize = 32

func localConnectionKey() ([]byte, error) {
	path := os.Getenv("RULEHUB_CONNECTION_KEY_FILE")
	if path == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return nil, err
		}
		path = filepath.Join(dir, "rulehub", "connection.key")
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if err := createConnectionKey(path); err != nil {
			return nil, err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() != connectionKeySize {
		return nil, errors.New("connection key must be a private 32-byte regular file")
	}
	return os.ReadFile(path)
}

func createConnectionKey(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".connection-key-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())

	key := make([]byte, connectionKeySize)
	rand.Read(key)
	_, writeErr := file.Write(key)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	if err := os.Link(file.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}
