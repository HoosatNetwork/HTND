package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const walletCLITestChild = "HTNWALLET_CLI_TEST_CHILD"

func TestWalletCLIProcess(t *testing.T) {
	if os.Getenv(walletCLITestChild) != "1" {
		return
	}
	separator := slices.Index(os.Args, "--")
	if separator < 0 {
		t.Fatal("no wallet command supplied")
	}
	os.Args = append([]string{"htnwallet"}, os.Args[separator+1:]...)
	main()
	os.Exit(0)
}

func runWalletCLI(t *testing.T, input string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestWalletCLIProcess$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), walletCLITestChild+"=1")
	cmd.Stdin = strings.NewReader(input)
	var stdoutBuffer, stderrBuffer bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdoutBuffer, &stderrBuffer
	err = cmd.Run()
	return stdoutBuffer.String(), stderrBuffer.String(), err
}

func TestHiddenPromptNamesBypassFlag(t *testing.T) {
	for _, test := range []struct {
		command string
		args    []string
		prompt  string
		flag    string
	}{
		{createSubCmd, nil, "Enter password for the key file:", "--password"},
		{importPrivateKeySubCmd, nil, "Enter the private key (hex):", "--private-key"},
		{importWebWalletSubCmd, []string{"--export=test-export"}, "Enter the web wallet export's password:", "--export-password"},
	} {
		t.Run(test.command, func(t *testing.T) {
			args := []string{test.command, "--keys-file", filepath.Join(t.TempDir(), "keys.json")}
			stdout, stderr, err := runWalletCLI(t, "unprinted-test-input\n", append(args, test.args...)...)
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
				t.Fatalf("command returned %v, want exit status 1. stderr: %s", err, stderr)
			}
			diagnostic := strings.TrimSpace(stderr)
			if stdout != "" || strings.Contains(diagnostic, "\n") ||
				!strings.Contains(diagnostic, test.prompt) || !strings.Contains(diagnostic, "standard input is not a terminal") ||
				!strings.HasSuffix(diagnostic, " "+test.flag) || strings.Contains(diagnostic, "unprinted-test-input") ||
				strings.Contains(diagnostic, "test-export") {
				t.Errorf("want one stderr diagnostic ending in %s, got stdout %q and stderr %q", test.flag, stdout, stderr)
			}
		})
	}
}
