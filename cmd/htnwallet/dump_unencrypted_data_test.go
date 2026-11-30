package main

import (
	"strings"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/keys"
)

func TestMLDSA44BackupNotice(t *testing.T) {
	pool := &keys.MLDSA44KeyPool{}
	multisig := &keys.File{
		ExtendedPublicKeys: []string{"a", "b"},
		MLDSA44Cosigners:   map[string]*keys.MLDSA44KeyPool{"a": pool},
	}
	const network = "hoosat-testnet"
	notice := mldsa44BackupNotice(multisig, network)
	for _, want := range []string{
		"network (hoosat-testnet) and secp256k1 signing mode (Schnorr)",
		"trusted export covering every cosigner and every used index on both key chains",
		"htnwallet export-mldsa44-keys --output <file>",
		"Refresh the export after growing or importing pools",
		"htnwallet import-mldsa44-keys --input <file>",
		"An available mnemonic can regenerate its own cosigner's pool",
		"htnwallet generate-mldsa44-keys --count <n>",
	} {
		if !strings.Contains(notice, want) {
			t.Errorf("backup notice lacks %q: %q", want, notice)
		}
	}

	multisig.ECDSA = true
	if notice := mldsa44BackupNotice(multisig, network); !strings.Contains(notice, "secp256k1 signing mode (ECDSA)") {
		t.Errorf("backup notice lacks the ECDSA signing mode: %q", notice)
	}

	for name, keysFile := range map[string]*keys.File{
		"a multisig wallet without ML-DSA-44 keys": {ExtendedPublicKeys: []string{"a", "b"}},
		"a single-sig wallet":                      {ExtendedPublicKeys: []string{"a"}, MLDSA44: pool},
	} {
		if notice := mldsa44BackupNotice(keysFile, network); notice != "" {
			t.Fatalf("%s got a backup notice: %q", name, notice)
		}
	}
}
