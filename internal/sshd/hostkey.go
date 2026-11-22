package sshd

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"

	gossh "golang.org/x/crypto/ssh"
)

// HostKeyFile is the name of the machine's SSH host key.
//
// It sits next to the node file, so $TNT_CONFIG_DIR moves both.
const HostKeyFile = "ssh_host_ed25519"

// HostKeyPath returns where the machine's SSH host key lives.
//
// The node file's own path decides: the key belongs to the machine, and
// the machine is what the node file describes.
func HostKeyPath(nodePath string) string {
	if nodePath == "" {
		return HostKeyFile
	}
	return filepath.Join(filepath.Dir(nodePath), HostKeyFile)
}

// LoadHostKey reads the machine's host key, making one if it is not
// there.
//
// The key belongs to the machine, not to a box: it is the same for every
// box the machine carries, and it survives a restart, so a client that
// remembers it is not told something new every time the machine comes
// back.
//
// A key that cannot be read is replaced. A machine that refuses to start
// because of a bad file is worse than a machine whose host key changed.
func LoadHostKey(path string) (gossh.Signer, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		signer, perr := gossh.ParsePrivateKey(raw)
		if perr == nil {
			return signer, nil
		}
	}

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("make the host key: %w", err)
	}

	encoded, err := gossh.MarshalPrivateKey(key, "tnt host key")
	if err != nil {
		return nil, fmt.Errorf("encode the host key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create the host key directory: %w", err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(encoded), 0o600); err != nil {
		return nil, fmt.Errorf("write the host key: %w", err)
	}

	signer, err := gossh.NewSignerFromKey(key)
	if err != nil {
		return nil, fmt.Errorf("make the host key signer: %w", err)
	}
	return signer, nil
}
