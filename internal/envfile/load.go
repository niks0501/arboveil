package envfile

import (
	"os"
	"path/filepath"

	"github.com/niks0501/arboveil/internal/redact"
)

func Load(root string, files []string, masker *redact.Masker) map[string]string {
	merged := make(map[string]string)
	for _, rel := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		doc := Parse(string(b))
		for k, v := range doc.Map() {
			if masker != nil {
				masker.AddEnv(k, v)
			}
			if _, exists := merged[k]; !exists {
				merged[k] = v
			}
		}
	}
	return merged
}
