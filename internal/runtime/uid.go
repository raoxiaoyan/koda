package runtime

import (
	"fmt"
	"os/user"
	"strconv"

	"github.com/kong/koda/internal/config"
)

// ResolvedUID holds the user/group IDs for container injection.
type ResolvedUID struct {
	UID int
	GID int
}

func (r ResolvedUID) String() string {
	return fmt.Sprintf("%d:%d", r.UID, r.GID)
}

// ResolveUID detects the host UID/GID.
// NOTE: Only used for postgres data volume ownership.
// Kong containers MUST NOT use host UID — they run as the internal 'kong' user
// to have write access to /usr/local/kong/logs etc.
// Plugin source is mounted read-only so UID mismatch is irrelevant.
func ResolveUID(cfg *config.RuntimeConfig) ResolvedUID {
	if cfg.UID > 0 {
		gid := cfg.GID
		if gid == 0 {
			gid = cfg.UID
		}
		return ResolvedUID{UID: cfg.UID, GID: gid}
	}
	u, err := user.Current()
	if err != nil {
		return ResolvedUID{UID: 1000, GID: 1000}
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return ResolvedUID{UID: 1000, GID: 1000}
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		gid = uid
	}
	return ResolvedUID{UID: uid, GID: gid}
}
