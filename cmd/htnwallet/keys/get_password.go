package keys

import (
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"
)

// GetPassword reads a wallet password, which can also be supplied with --password.
func GetPassword(prompt string) string {
	return GetSecret(prompt, "--password")
}

// GetSecret reads hidden terminal input. On error it prints a diagnostic and exits.
// On non-terminal input the diagnostic names the flag that supplies the same value.
func GetSecret(prompt, flag string) string {
	p, err := readPassword(int(syscall.Stdin), prompt, flag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return p
}

// readPassword was adapted from https://gist.github.com/jlinoff/e8e26b4ffa38d379c7f1891fd174a6d0#file-getpassword2-go
func readPassword(fd int, prompt, flag string) (string, error) {
	if !term.IsTerminal(fd) {
		return "", fmt.Errorf("cannot ask %q because standard input is not a terminal. Supply the value with %s",
			strings.TrimSpace(prompt), flag)
	}

	// Get the initial state of the terminal.
	initialTermState, err := term.GetState(fd)
	if err != nil {
		return "", err
	}

	// Restore it in the event of an interrupt.
	// CITATION: Konstantin Shaposhnikov - https://groups.google.com/forum/#!topic/golang-nuts/kTVAbtee9UA
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-c
		_ = term.Restore(fd, initialTermState)
		os.Exit(1)
	}()
	// Stop looking for ^C on the channel.
	defer signal.Stop(c)

	// Now get the password.
	fmt.Print(prompt)
	p, err := term.ReadPassword(fd)
	fmt.Println()
	if err != nil {
		return "", err
	}

	return string(p), nil
}
