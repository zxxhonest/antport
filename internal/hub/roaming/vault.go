package roaming

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"antport/internal/hub/domain"
)

// BondingVault encrypts/decrypts BLE bonding state (LTK/IRK/GATT Cache) at rest using AES-256-GCM.
type BondingVault struct {
	aead cipher.AEAD
}

// NewBondingVault loads or creates a 32-byte master key (0600) inside dataDir (or derives one in-memory if empty).
func NewBondingVault(dataDir string) (*BondingVault, error) {
	var key [32]byte
	if dataDir != "" {
		keyPath := filepath.Join(dataDir, "roaming_vault.key")
		if raw, err := os.ReadFile(keyPath); err == nil && len(raw) == 32 {
			copy(key[:], raw)
		} else {
			if _, err := rand.Read(key[:]); err != nil {
				return nil, err
			}
			_ = os.MkdirAll(dataDir, 0o700)
			if err := os.WriteFile(keyPath, key[:], 0o600); err != nil {
				return nil, err
			}
		}
	} else {
		if _, err := rand.Read(key[:]); err != nil {
			return nil, err
		}
	}
	return NewBondingVaultFromSecret(key[:])
}

// NewBondingVaultFromSecret constructs a BondingVault using SHA-256 key derivation over secret.
func NewBondingVaultFromSecret(secret []byte) (*BondingVault, error) {
	sum := sha256.Sum256(secret)
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &BondingVault{aead: aead}, nil
}

func (v *BondingVault) Seal(st domain.BondingState) ([]byte, error) {
	plain, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return v.aead.Seal(nonce, nonce, plain, nil), nil
}

func (v *BondingVault) Open(blob []byte) (domain.BondingState, error) {
	ns := v.aead.NonceSize()
	if len(blob) < ns {
		return domain.BondingState{}, errors.New("vault: ciphertext too short")
	}
	plain, err := v.aead.Open(nil, blob[:ns], blob[ns:], nil)
	if err != nil {
		return domain.BondingState{}, err
	}
	var st domain.BondingState
	if err := json.Unmarshal(plain, &st); err != nil {
		return domain.BondingState{}, err
	}
	return st, nil
}
