package store

import (
	"os"
	"os/user"
	"strings"
)

// currentUserName returns the name of the account running the process —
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
func currentUserName() string {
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

// localPart reduces a user name to something that can go in an email
// address.
//
// On Windows the name is DOMAIN\joshua, and a backslash has no business in
// an email address, so only the part after the last separator is kept.
func localPart(name string) string {
	if i := strings.LastIndexAny(name, `\/`); i >= 0 {
		name = name[i+1:]
	}

	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}

	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "user"
	}
	return out
}
