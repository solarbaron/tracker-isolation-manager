package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	keyFile = "master.key"
	dbFile  = "tim.db"
	keySize = 32

	blobVersion = 1
)

// errDamaged deliberately says nothing about the content.
var errDamaged = errors.New("stored data is damaged or was changed by someone else")

type box struct{ aead cipher.AEAD }

func newBox(key []byte) (*box, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	a, err := cipher.NewGCM(b)
	if err != nil {
		return nil, err
	}
	return &box{a}, nil
}

// rowID names the one place a blob is valid. Table names contain no NUL, so two
// different rows can never give the same bytes.
func rowID(table, key string) []byte {
	return append([]byte("tim\x00"+table+"\x00"), key...)
}

// seal returns version || nonce || ciphertext.
func (b *box) seal(table, key string, plain []byte) []byte {
	out := make([]byte, 1+b.aead.NonceSize(), 1+b.aead.NonceSize()+len(plain)+b.aead.Overhead())
	out[0] = blobVersion
	rand.Read(out[1:]) // never fails: the program ends if the system has no randomness
	return b.aead.Seal(out, out[1:], plain, rowID(table, key))
}

func (b *box) open(table, key string, blob []byte) ([]byte, error) {
	n := 1 + b.aead.NonceSize()
	if len(blob) < n || blob[0] != blobVersion {
		return nil, errDamaged
	}
	plain, err := b.aead.Open(nil, blob[1:n], blob[n:], rowID(table, key))
	if err != nil {
		return nil, errDamaged
	}
	return plain, nil
}

// loadKey reads the master key, or makes one if this is a brand new folder.
// A new key next to existing data would make that data unreadable for good, so
// that case is refused.
func loadKey(dir string) ([]byte, error) {
	path := filepath.Join(dir, keyFile)
	key, err := readKey(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return key, err
	}
	if hasData(dir) {
		// Another process may have made the key and the database just now.
		key, err = readKey(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s is missing but the database already has data: put the key back", path)
		}
		return key, err
	}
	if err := createKey(dir, path); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("create master key: %w", err)
	}
	return readKey(path)
}

func hasData(dir string) bool {
	// The write-ahead log counts: after a crash it can hold data on its own.
	for _, n := range []string{dbFile, dbFile + "-wal"} {
		if st, err := os.Stat(filepath.Join(dir, n)); err == nil && st.Size() > 0 {
			return true
		}
	}
	return false
}

func readKey(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat() // of the open file, so it cannot be exchanged in between
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a normal file", path)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s can be read or changed by other users (mode %04o): run chmod 600 on it", path, st.Mode().Perm())
	}
	key, err := io.ReadAll(io.LimitReader(f, keySize+1))
	if err != nil {
		return nil, err
	}
	if len(key) != keySize {
		return nil, fmt.Errorf("%s must be exactly %d bytes long", path, keySize)
	}
	return key, nil
}

// createKey writes a temporary file and links it into place. A link never
// replaces an existing key, and a crash never leaves half a key behind.
func createKey(dir, path string) (err error) {
	f, err := os.CreateTemp(dir, ".master-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	key := make([]byte, keySize)
	rand.Read(key)
	if _, err := f.Write(key); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := os.Link(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
