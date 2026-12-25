package config

import (
	"os"
	"path/filepath"
)

// ComposeFileNames is the order Compose itself looks in.
var ComposeFileNames = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}

// ComposeFile names the Compose file at the top of root, or "". A link is not
// followed: it may lead to a network share.
func ComposeFile(root string) string {
	for _, name := range ComposeFileNames {
		if info, err := os.Lstat(filepath.Join(root, name)); err == nil && info.Mode().IsRegular() {
			return name
		}
	}
	return ""
}
