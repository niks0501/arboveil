package envfile

import (
	"os"
	"path/filepath"

	"github.com/niks0501/arboveil/internal/fileinput"
	"github.com/niks0501/arboveil/internal/redact"
)

func Load(root string, files []string, masker *redact.Masker) map[string]string {
	merged, _ := load(root, files, masker, func(path string) ([]byte, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, nil
		}
		return b, nil
	})
	return merged
}

func LoadTracked(root string, files []string, masker *redact.Masker, inputs *fileinput.Snapshot) (map[string]string, error) {
	return load(root, files, masker, inputs.ReadFile)
}

func load(root string, files []string, masker *redact.Masker, read func(string) ([]byte, error)) (map[string]string, error) {
	merged := make(map[string]string)
	for _, rel := range files {
		b, err := read(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		if b == nil {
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
	return merged, nil
}
