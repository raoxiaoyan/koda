package runtime

import (
	"fmt"
	"os/user"
	"strconv"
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
func ResolveUID(uid, gid int) ResolvedUID {
	if uid > 0 {
		if gid == 0 {
			gid = uid
		}
		return ResolvedUID{UID: uid, GID: gid}
	}
	u, err := user.Current()
	if err != nil {
		return ResolvedUID{UID: 1000, GID: 1000}
	}
	detectedUID, err := strconv.Atoi(u.Uid)
	if err != nil {
		return ResolvedUID{UID: 1000, GID: 1000}
	}
	detectedGID, err := strconv.Atoi(u.Gid)
	if err != nil {
		detectedGID = detectedUID
	}
	return ResolvedUID{UID: detectedUID, GID: detectedGID}
}
