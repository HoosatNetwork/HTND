package keys

import (
	"strings"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet"
	"github.com/HoosatNetwork/HTND/v2/domain/dagconfig"
)

// TestImportedMnemonicSpacing pins that a mnemonic typed with a doubled space or a tab between two
// words is imported as the same wallet as the words written with single spaces.
//
// The keys are derived from the mnemonic's exact bytes, and the validity check accepts any white
// space between the words. Such a mnemonic used to be imported as typed, which is a different wallet -
// secp256k1 keys and ML-DSA-44 keys alike - than the one a backup of the words restores.
func TestImportedMnemonicSpacing(t *testing.T) {
	params := &dagconfig.MainnetParams
	written, err := libhtnwallet.CreateMnemonic()
	if err != nil {
		t.Fatalf("CreateMnemonic: %+v", err)
	}
	keysOf := func(mnemonic string) string {
		t.Helper()
		extendedPublicKey, err := libhtnwallet.MasterPublicKeyFromMnemonic(params, mnemonic, false)
		if err != nil {
			t.Fatalf("MasterPublicKeyFromMnemonic: %+v", err)
		}
		hashes, err := libhtnwallet.MLDSA44PublicKeyHashes(mnemonic, libhtnwallet.ExternalKeychain, 0, 1, false)
		if err != nil {
			t.Fatalf("MLDSA44PublicKeyHashes: %+v", err)
		}
		return extendedPublicKey + " " + string(hashes[0])
	}
	want := keysOf(written)

	for name, typed := range map[string]string{
		"a doubled space":      strings.Replace(written, " ", "  ", 1),
		"a tab":                strings.Replace(written, " ", "\t", 1),
		"a nonbreaking space":  strings.Replace(written, " ", "\u00a0", 1),
		"an ideographic space": strings.Replace(written, " ", "\u3000", 1),
	} {
		mnemonic, respaced, err := importedMnemonic(typed, false)
		if err != nil {
			t.Fatalf("%s: importedMnemonic: %+v", name, err)
		}
		if !respaced || mnemonic != written {
			t.Fatalf("%s: imported %q (respaced: %v), want the words with single spaces", name, mnemonic, respaced)
		}
		if keysOf(mnemonic) != want {
			t.Fatalf("%s: the imported mnemonic gives other keys than the words with single spaces", name)
		}

		// --raw-mnemonic keeps what an earlier version imported: the typed string, a different wallet.
		raw, respaced, err := importedMnemonic(typed, true)
		if err != nil {
			t.Fatalf("%s: importedMnemonic with raw: %+v", name, err)
		}
		if respaced || raw != typed || keysOf(raw) == want {
			t.Fatalf("%s: a raw import changed the typed mnemonic, or gave the same keys as the respaced one", name)
		}
	}

	mnemonic, respaced, err := importedMnemonic(written, false)
	if err != nil || respaced || mnemonic != written {
		t.Fatalf("a mnemonic with single spaces was changed (%v) or refused (%v)", respaced, err)
	}
	if _, _, err := importedMnemonic(written+" abandon", false); err == nil {
		t.Fatalf("an invalid mnemonic was imported")
	}
}
