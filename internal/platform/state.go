package platform

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultStateDSN is the database the platform serves when nothing names
// another one.
const DefaultStateDSN = "root@tcp(127.0.0.1:4000)/tnt"

// defaultStateDSN is kept for callers inside this package.
const defaultStateDSN = DefaultStateDSN

// StateCredentialName is the systemd credential file that holds the state
// DSN when the service is started with LoadCredential=state-dsn:... .
const StateCredentialName = "state-dsn"

// DefaultStateDSNValue returns the DSN of the platform's database,
// without resolving a file reference.
func DefaultStateDSNValue() string {
	if dsn := strings.TrimSpace(os.Getenv("TNT_STATE_DSN")); dsn != "" {
		return dsn
	}
	return defaultStateDSN
}

// ResolveStateDSN returns the database DSN to use.
//
// The value may name the DSN directly or point at a file with "@/path";
// the file is how systemd's LoadCredential= hands the secret to the
// daemon without putting it on the command line or in the environment.
// When value is empty, TNT_STATE_DSN is tried, then the systemd credential
// in $CREDENTIALS_DIRECTORY/state-dsn, and finally the default DSN.
//
// `tnt server` passes the state from its configuration file, which is
// non-empty (or defaults to DefaultStateDSN), so its options come only
// from that file. `tnt gateway` resolves its --state flag through here.
func ResolveStateDSN(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		value = strings.TrimSpace(os.Getenv("TNT_STATE_DSN"))
	}
	if value == "" {
		if dir := strings.TrimSpace(os.Getenv("CREDENTIALS_DIRECTORY")); dir != "" {
			path := filepath.Join(dir, StateCredentialName)
			if _, err := os.Stat(path); err == nil {
				value = "@" + path
			} else if !os.IsNotExist(err) {
				return "", fmt.Errorf("read the state credential: %w", err)
			}
		}
	}
	if strings.HasPrefix(value, "@") {
		path := strings.TrimPrefix(value, "@")
		if path == "" {
			return "", fmt.Errorf("state file reference is empty")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read the state DSN file: %w", err)
		}
		value = strings.TrimSpace(string(data))
		if value == "" {
			return "", fmt.Errorf("state DSN file %s is empty", path)
		}
	}
	if value == "" {
		value = defaultStateDSN
	}
	return value, nil
}
