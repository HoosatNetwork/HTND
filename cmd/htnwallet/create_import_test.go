package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/keys"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet"
	"github.com/HoosatNetwork/HTND/v2/domain/dagconfig"
)

func TestCreateImportMnemonicReportsNormalizedWhitespace(t *testing.T) {
	const canonical = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"
	const password = "test password"
	legacy := strings.Replace(canonical, " ", "\t", 1)
	for _, test := range []struct {
		name, input, flag, want string
	}{
		{"canonical", canonical, "", canonical},
		{"normalized", legacy, "--normalize-mnemonic", canonical},
		{"raw", legacy, "--raw-mnemonic", legacy},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "keys.json")
			args := []string{createSubCmd, "--import", "--password", password, "--keys-file", path}
			if test.flag != "" {
				args = append(args, test.flag)
			}
			stdout, stderr, err := runWalletCLI(t, "  "+test.input+"\u00a0\n", args...)
			if err != nil || stderr != "" {
				t.Fatalf("create returned %v, stdout %q, stderr %q", err, stdout, stderr)
			}
			for _, phrase := range []string{
				"Normalized whitespace between words in mnemonic #1 to single spaces.",
				"import again with --raw-mnemonic and the original separators.",
			} {
				if shown := strings.Contains(stdout, phrase); shown != (test.flag == "--normalize-mnemonic") {
					t.Errorf("notice phrase %q present = %t in %s mode. Output: %q", phrase, shown, test.name, stdout)
				}
			}

			file, err := keys.ReadKeysFile(&dagconfig.MainnetParams, path)
			if err != nil {
				t.Fatal(err)
			}
			mnemonics, err := file.DecryptMnemonics(password)
			if err != nil {
				t.Fatal(err)
			}
			if len(mnemonics) != 1 || mnemonics[0] != test.want {
				t.Error("stored mnemonic has incorrect whitespace")
			}
		})
	}
}

func TestRawMnemonicHelpDescribesLegacySpacing(t *testing.T) {
	stdout, stderr, err := runWalletCLI(t, "", createSubCmd, "--help")
	if err != nil {
		t.Fatalf("create --help returned %v, stderr %q", err, stderr)
	}
	help := strings.Join(strings.Fields(stdout+"\n"+stderr), " ")
	if !strings.Contains(help, "--raw-mnemonic With --import, preserve legacy whitespace between mnemonic words") {
		t.Errorf("unexpected raw mnemonic help: %s", help)
	}
}

func TestLegacyMnemonicReimportRequiresSpacingChoice(t *testing.T) {
	const canonical = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"
	const password = "test password"
	legacy := strings.Replace(canonical, " ", "\t", 1)
	path := filepath.Join(t.TempDir(), "keys.json")
	file, err := keys.NewFileFromMnemonic(&dagconfig.MainnetParams, legacy, password)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.SetPath(&dagconfig.MainnetParams, path, true); err != nil {
		t.Fatal(err)
	}
	if err := file.Save(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	args := []string{createSubCmd, "--import", "--yes", "--password", password, "--keys-file", path}
	_, stderr, err := runWalletCLI(t, legacy+"\n", args...)
	if err == nil || !strings.Contains(stderr, "--raw-mnemonic") ||
		!strings.Contains(stderr, "--normalize-mnemonic") ||
		!strings.Contains(stderr, "secp256k1 and ML-DSA-44 keys") {
		t.Errorf("reimport returned %v, stderr %q, want an explicit choice with both key families named", err, stderr)
	}
	if strings.Contains(stderr, legacy) {
		t.Error("the error echoed the mnemonic")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("reimport without a spacing choice replaced the legacy keys file")
	}

	_, stderr, err = runWalletCLI(t, legacy+"\n", append(args, "--raw-mnemonic", "--normalize-mnemonic")...)
	if err == nil || !strings.Contains(stderr, "mutually exclusive") {
		t.Errorf("reimport with conflicting choices returned %v, stderr %q", err, stderr)
	}
	after, err = os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("conflicting spacing choices changed the legacy file, read error %v", err)
	}

	_, stderr, err = runWalletCLI(t, legacy+"\n", append(args, "--raw-mnemonic")...)
	if err != nil {
		t.Fatalf("explicit legacy restore returned %v, stderr %q", err, stderr)
	}
	reloaded, err := keys.ReadKeysFile(&dagconfig.MainnetParams, path)
	if err != nil {
		t.Fatal(err)
	}
	wantHash, _ := file.MLDSA44.PublicKeyHash(libhtnwallet.ExternalKeychain, 0)
	gotHash, ok := reloaded.MLDSA44.PublicKeyHash(libhtnwallet.ExternalKeychain, 0)
	if !ok || !bytes.Equal(gotHash, wantHash) || !slices.Equal(reloaded.ExtendedPublicKeys, file.ExtendedPublicKeys) {
		t.Error("explicit legacy restore derived different keys")
	}
}
