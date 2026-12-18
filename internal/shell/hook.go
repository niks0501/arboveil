package shell

import (
	"fmt"
	"os"
	"strings"
)

func RunHook(dir, cmdStr string, env map[string]string) error {
	return RunWithEnv(dir, cmdStr, env, os.Environ())
}
func RunWithEnv(dir, cmdStr string, env map[string]string, caller []string) error {
	cmd := Command(cmdStr)
	cmd.Dir = dir
	cmd.Env = append([]string{}, caller...)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
