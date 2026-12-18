package shell

import (
	"fmt"
	"os"
	"strings"
)

func RunHook(dir, cmdStr string, env map[string]string) error {
	cmd := Command(cmdStr)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		cmd.Env = append(cmd.Env, kv)
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
