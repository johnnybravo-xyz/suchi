// SPDX-License-Identifier: AGPL-3.0-or-later

// Package crypto is the small AEAD envelope suchi uses to seal
// operator-supplied secrets (password-manager style) before they land
// in SQLite.
//
// Design:
//
//   - Symmetric AES-256-GCM.
//   - Key material lives at DATA_DIR/.decrypt-key (auto-generated 0600
//     on first boot).
//   - Each seal produces a nonce-prefixed ciphertext: 12-byte GCM
//     nonce | ciphertext | 16-byte tag. Stored as a BLOB — no base64
//     inflation.
//   - Loss of .decrypt-key means loss of ALL stored passwords, which
//     is the correct property (backups of the DB alone can't recover
//     secrets). Operators back up DATA_DIR wholesale.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
)

// KeySize is the byte length of the .decrypt-key file. AES-256 →
// 32 bytes.
const KeySize = 32

// AEADKey is a loaded AES-256-GCM key.
type AEADKey struct {
	aead cipher.AEAD
}

// LoadKey opens an existing credential key without creating or changing it.
func LoadKey(path string) (*AEADKey, error) {
	key, _, err := readKey(path)
	if err != nil {
		return nil, err
	}
	return newFromBytes(key)
}

// CheckKeyFile validates a key without exposing its contents. It returns the
// permission bits, or zero on Windows where they don't describe the ACL.
func CheckKeyFile(path string) (os.FileMode, error) {
	_, mode, err := readKey(path)
	return mode, err
}

func readKey(path string) ([]byte, os.FileMode, error) {
	// Reject pipes before opening them. Follow links for projected secrets.
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("crypto: %s is not a regular file; point DECRYPT_KEY_FILE at the original key", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, fmt.Errorf("crypto: check that the Suchi account can read the original key: %w", err)
	}
	defer f.Close()
	// Check the actual file we opened, even if a mount changed underneath us.
	opened, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !os.SameFile(info, opened) {
		return nil, 0, fmt.Errorf("crypto: %s changed while opening the key; retry with a stable key file", path)
	}
	var mode os.FileMode
	if runtime.GOOS != "windows" {
		mode = opened.Mode().Perm()
		if mode&0o022 != 0 {
			return nil, 0, fmt.Errorf("crypto: %s (mode %04o) is writable by group or others; verify the original key, then chmod 600 or mount it mode 0400", path, mode)
		}
	}
	if opened.Size() != KeySize {
		return nil, 0, fmt.Errorf("crypto: %s has length %d, want %d; restore the original key from backup", path, opened.Size(), KeySize)
	}
	key := make([]byte, KeySize)
	if _, err := io.ReadFull(f, key); err != nil {
		return nil, 0, fmt.Errorf("crypto: read %s: %w", path, err)
	}
	return key, mode, nil
}

// LoadOrCreateKey generates a mode-0600 key only if path is absent. Callers
// must first rule out existing credentials that require a missing key.
func LoadOrCreateKey(path string) (*AEADKey, error) {
	existing, err := LoadKey(path)
	if !errors.Is(err, os.ErrNotExist) {
		return existing, err
	}
	key := make([]byte, KeySize)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("crypto: read random: %w", err)
	}
	// Never overwrite a concurrent creation or follow a dangling symlink.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("crypto: create key: %w", err)
	}
	_, err = f.Write(key)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, fmt.Errorf("crypto: write %s: %w", path, err)
	}
	return newFromBytes(key)
}

func newFromBytes(key []byte) (*AEADKey, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("crypto: aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("crypto: gcm: %w", err)
	}
	return &AEADKey{aead: aead}, nil
}

// Seal encrypts plaintext with a fresh random nonce. Returns
// nonce || ciphertext || tag as one BLOB — self-contained, no extra
// metadata columns needed.
func (k *AEADKey) Seal(plaintext []byte) ([]byte, error) {
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("crypto: nonce: %w", err)
	}
	// AEAD.Seal appends ciphertext+tag to the dst (first arg); passing
	// nonce as dst prefixes the result with the nonce in place.
	return k.aead.Seal(nonce, nonce, plaintext, nil), nil
}

// Open reverses Seal. Returns an error on any tampering — length
// short, bad nonce, invalid tag.
func (k *AEADKey) Open(sealed []byte) ([]byte, error) {
	ns := k.aead.NonceSize()
	if len(sealed) < ns+k.aead.Overhead() {
		return nil, errors.New("crypto: sealed value too short")
	}
	nonce, ct := sealed[:ns], sealed[ns:]
	return k.aead.Open(nil, nonce, ct, nil)
}
