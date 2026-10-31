package supervisor

import (
	"bytes"
	"os/exec"
	"testing"
)

// runPython runs a script with python3 -I, one argument, and stdin.
func runPython(t *testing.T, script, arg string, stdin []byte) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		return "", err
	}
	cmd := exec.Command("python3", "-I", "-c", script, arg)
	cmd.Stdin = bytes.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
