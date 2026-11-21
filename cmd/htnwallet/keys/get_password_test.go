package keys

import (
	"os"
	"strings"
	"testing"
)

// A prompt on a pipe (no terminal) returns an error that says what to do, not a panic.
func TestReadPasswordWithoutTerminal(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()

	_, err = readPassword(int(r.Fd()), "Password:", "--password")
	if err == nil {
		t.Fatal("expected an error for a non-terminal input")
	}
	for _, want := range []string{`"Password:"`, "not a terminal", "--password"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}
