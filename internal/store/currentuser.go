package store

import (
	"os"
	"os/user"
	"strings"
)

// CurrentUserName returns the name of the person running the process —
// the same thing the whoami command prints.
//
// os/user is the portable way to ask:
//
//   - On Windows it calls the security API and returns the SAM-compatible
//     name, DOMAIN\user. That is exactly what whoami prints, so the two
//     agree.
//   - On Unix it looks the uid up in the password database, with or
//     without cgo.
//
// It can fail, though. A statically linked binary in a container often has
// a uid that is not in /etc/passwd, and then os/user has nothing to go on.
// The environment variables are the fallback — they are what Windows and
// Unix set for the same purpose.
func CurrentUserName() string {
	if u, err := user.Current(); err == nil {
		if name := strings.TrimSpace(u.Username); name != "" {
			return name
		}
	}

	// Windows sets both of these. The domain-qualified form is what
	// whoami prints, so keep it.
	if domain := strings.TrimSpace(os.Getenv("USERDOMAIN")); domain != "" {
		if name := strings.TrimSpace(os.Getenv("USERNAME")); name != "" {
			return domain + `\` + name
		}
	}
	if name := strings.TrimSpace(os.Getenv("USERNAME")); name != "" {
		return name
	}
	if name := strings.TrimSpace(os.Getenv("USER")); name != "" {
		return name
	}
	if name := strings.TrimSpace(os.Getenv("LOGNAME")); name != "" {
		return name
	}
	return "unknown"
}
