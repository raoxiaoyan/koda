package kodaassets

import (
	"embed"
	"io/fs"
)

//go:embed all:versions
var embeddedVersions embed.FS

func VersionsFS() fs.FS {
	sub, err := fs.Sub(embeddedVersions, "versions")
	if err != nil {
		panic(err)
	}
	return sub
}
