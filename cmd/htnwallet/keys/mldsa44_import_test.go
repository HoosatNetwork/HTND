package keys

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet"
	"github.com/HoosatNetwork/HTND/v2/domain/dagconfig"
)

type importTestCosigner struct {
	key  string
	pool *MLDSA44KeyPool // 8 indexes on both key chains
}

func newImportTestCosigner(t *testing.T) importTestCosigner {
	t.Helper()
	mnemonic, err := libhtnwallet.CreateMnemonic()
	if err != nil {
		t.Fatal(err)
	}
	key, err := libhtnwallet.MasterPublicKeyFromMnemonic(&dagconfig.MainnetParams, mnemonic, true)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := NewMLDSA44KeyPool(mnemonic, 8, true)
	if err != nil {
		t.Fatal(err)
	}
	return importTestCosigner{key: key, pool: pool}
}

// prefix returns a copy of the first receive and change hashes of c's pool.
func (c importTestCosigner) prefix(receive, change int) *MLDSA44KeyPool {
	return &MLDSA44KeyPool{
		ExternalPublicKeyHashes: append([][]byte(nil), c.pool.ExternalPublicKeyHashes[:receive]...),
		InternalPublicKeyHashes: append([][]byte(nil), c.pool.InternalPublicKeyHashes[:change]...),
	}
}

// importTestWallet returns a multisig wallet over all whose first `local` cosigners are backed
// by its mnemonics.
func importTestWallet(t *testing.T, local int, all ...importTestCosigner) *File {
	t.Helper()
	file := newTestFile(t, filepath.Join(t.TempDir(), "keys.json"), 2)
	file.EncryptedMnemonics = make([]*EncryptedMnemonic, local)
	file.ExtendedPublicKeys = nil
	for i, c := range all {
		file.ExtendedPublicKeys = append(file.ExtendedPublicKeys, c.key)
		if i < local {
			file.EncryptedMnemonics[i] = &EncryptedMnemonic{cipher: []byte{1}, salt: []byte{2}}
		}
	}
	if local == 1 {
		index, err := libhtnwallet.MinimumCosignerIndex(file.ExtendedPublicKeys[:1], file.ExtendedPublicKeys)
		if err != nil {
			t.Fatal(err)
		}
		file.CosignerIndex = index
	}
	return file
}

// writeImportTestFile writes an exchange file holding pools, as ExportMLDSA44Cosigners does.
func writeImportTestFile(t *testing.T, wallet *File, pools map[string]*MLDSA44KeyPool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "exchange.json")
	exporter := &File{ExtendedPublicKeys: wallet.ExtendedPublicKeys, MLDSA44Cosigners: pools}
	if _, err := exporter.ExportMLDSA44Cosigners(&dagconfig.MainnetParams, path); err != nil {
		t.Fatal(err)
	}
	return path
}

func importTestSnapshot(t *testing.T, file *File) []byte {
	t.Helper()
	encoded, err := json.Marshal(mldsa44CosignersToJSON(file.MLDSA44Cosigners))
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func importTestPool(t *testing.T, file *File, path string, want int) {
	t.Helper()
	got, err := file.ImportMLDSA44Cosigners(&dagconfig.MainnetParams, path)
	if err != nil {
		t.Fatalf("ImportMLDSA44Cosigners: %+v", err)
	}
	if got != want {
		t.Fatalf("ImportMLDSA44Cosigners counted %d pools, want %d", got, want)
	}
}

func assertImportTestChains(t *testing.T, file *File, c importTestCosigner, receive, change int) {
	t.Helper()
	pool := file.MLDSA44Cosigners[c.key]
	if pool == nil {
		t.Fatalf("no pool for %s", c.key)
	}
	want := c.prefix(receive, change)
	if !pool.agreesWith(want) || len(pool.ExternalPublicKeyHashes) != receive || len(pool.InternalPublicKeyHashes) != change {
		t.Fatalf("pool covers %d/%d indexes, want %d/%d of the cosigner's own keys",
			len(pool.ExternalPublicKeyHashes), len(pool.InternalPublicKeyHashes), receive, change)
	}
}

// TestMLDSA44ImportKeepsLocalPool pins that an import never changes a pool of this wallet's own
// keys: a file copy that agrees with it is ignored, whatever extra indexes it carries.
func TestMLDSA44ImportKeepsLocalPool(t *testing.T) {
	local, peer, other := newImportTestCosigner(t), newImportTestCosigner(t), newImportTestCosigner(t)
	for _, test := range []struct {
		name                        string
		storedReceive, storedChange int
		receive, change             int
	}{
		{"longer receive chain", 4, 2, 8, 2},
		{"longer receive chain, larger size", 2, 4, 8, 4},
		{"longer change chain", 4, 2, 4, 8},
		{"longer both chains", 4, 2, 8, 8},
		{"shorter", 4, 2, 2, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			wallet := importTestWallet(t, 1, local, peer)
			wallet.MLDSA44Cosigners = map[string]*MLDSA44KeyPool{local.key: local.prefix(test.storedReceive, test.storedChange)}
			before := importTestSnapshot(t, wallet)

			// The stored prefix, followed by other keys.
			copied := local.prefix(min(test.receive, test.storedReceive), min(test.change, test.storedChange))
			copied.ExternalPublicKeyHashes = append(copied.ExternalPublicKeyHashes, other.pool.ExternalPublicKeyHashes[len(copied.ExternalPublicKeyHashes):test.receive]...)
			copied.InternalPublicKeyHashes = append(copied.InternalPublicKeyHashes, other.pool.InternalPublicKeyHashes[len(copied.InternalPublicKeyHashes):test.change]...)
			importTestPool(t, wallet, writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{local.key: copied}), 0)
			if after := importTestSnapshot(t, wallet); !bytes.Equal(after, before) {
				t.Fatalf("the import changed the local pool:\nbefore %s\nafter  %s", before, after)
			}
		})
	}

	t.Run("disagreeing copy", func(t *testing.T) {
		wallet := importTestWallet(t, 1, local, peer)
		wallet.MLDSA44Cosigners = map[string]*MLDSA44KeyPool{local.key: local.prefix(4, 2)}
		before := importTestSnapshot(t, wallet)
		path := writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{local.key: other.prefix(4, 2), peer.key: peer.prefix(4, 4)})
		if _, err := wallet.ImportMLDSA44Cosigners(&dagconfig.MainnetParams, path); err == nil {
			t.Fatalf("imported a file whose copy of the local pool differs from it")
		}
		if after := importTestSnapshot(t, wallet); !bytes.Equal(after, before) {
			t.Fatalf("a refused import changed the wallet:\nbefore %s\nafter  %s", before, after)
		}
	})
}

// TestMLDSA44ImportLeavesMissingLocalPoolAbsent pins that a local pool comes only from the mnemonic.
func TestMLDSA44ImportLeavesMissingLocalPoolAbsent(t *testing.T) {
	local, peer, other := newImportTestCosigner(t), newImportTestCosigner(t), newImportTestCosigner(t)
	wallet := importTestWallet(t, 1, local, peer)
	path := writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{local.key: other.prefix(4, 4), peer.key: peer.prefix(4, 4)})
	importTestPool(t, wallet, path, 1)
	if _, ok := wallet.MLDSA44Cosigners[local.key]; ok {
		t.Fatalf("the import created the local pool")
	}
	assertImportTestChains(t, wallet, peer, 4, 4)
}

// TestMLDSA44ImportRefusesUnknownLocalKeys pins that a wallet whose local keys cannot be told
// apart without decrypting takes no import at all.
func TestMLDSA44ImportRefusesUnknownLocalKeys(t *testing.T) {
	a, b, c := newImportTestCosigner(t), newImportTestCosigner(t), newImportTestCosigner(t)
	wallet := importTestWallet(t, 2, a, b, c)
	if _, known := wallet.KnownLocalCosignerKeys(); known {
		t.Fatalf("fixture: two mnemonics of three keys should leave the local keys unknown")
	}
	path := writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{c.key: c.prefix(4, 4)})
	if _, err := wallet.ImportMLDSA44Cosigners(&dagconfig.MainnetParams, path); err == nil {
		t.Fatalf("imported into a wallet whose local keys are unknown")
	}
	if len(wallet.MLDSA44Cosigners) != 0 {
		t.Fatalf("a refused import added %d pools", len(wallet.MLDSA44Cosigners))
	}
}

// TestMLDSA44ImportMergesEachChain pins that a cosigner's pool grows chain by chain and never loses
// indexes it already had, so later imports are still checked against them.
func TestMLDSA44ImportMergesEachChain(t *testing.T) {
	local, peer, other := newImportTestCosigner(t), newImportTestCosigner(t), newImportTestCosigner(t)
	// The peer's 8/2 pool, then its 4/4 pool.
	exchanged := func(t *testing.T) *File {
		wallet := importTestWallet(t, 1, local, peer)
		importTestPool(t, wallet, writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{peer.key: peer.prefix(8, 2)}), 1)
		importTestPool(t, wallet, writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{peer.key: peer.prefix(4, 4)}), 1)
		return wallet
	}
	t.Run("no loss", func(t *testing.T) {
		wallet := exchanged(t)
		assertImportTestChains(t, wallet, peer, 8, 4)
		importTestPool(t, wallet, writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{peer.key: peer.prefix(8, 4)}), 0)
		importTestPool(t, wallet, writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{peer.key: peer.prefix(4, 4)}), 0)
	})
	t.Run("later difference refused", func(t *testing.T) {
		wallet := exchanged(t)
		before := importTestSnapshot(t, wallet)
		changed := peer.prefix(6, 4)
		changed.ExternalPublicKeyHashes[5] = other.pool.ExternalPublicKeyHashes[5]
		path := writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{peer.key: changed})
		if _, err := wallet.ImportMLDSA44Cosigners(&dagconfig.MainnetParams, path); err == nil {
			t.Fatalf("imported a receive key at index 5 that differs from the stored one")
		}
		if after := importTestSnapshot(t, wallet); !bytes.Equal(after, before) {
			t.Fatalf("a refused import changed the wallet:\nbefore %s\nafter  %s", before, after)
		}
	})
}

// TestMLDSA44ImportPeerPools pins the ordinary exchange: a peer pool is added and extended, and a
// file with one differing pool changes nothing.
func TestMLDSA44ImportPeerPools(t *testing.T) {
	local, peer, third, other := newImportTestCosigner(t), newImportTestCosigner(t), newImportTestCosigner(t), newImportTestCosigner(t)
	wallet := importTestWallet(t, 1, local, peer, third)
	wallet.MLDSA44Cosigners = map[string]*MLDSA44KeyPool{local.key: local.prefix(4, 4)}
	importTestPool(t, wallet, writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{peer.key: peer.prefix(4, 4)}), 1)
	importTestPool(t, wallet, writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{peer.key: peer.prefix(8, 8)}), 1)
	assertImportTestChains(t, wallet, peer, 8, 8)

	before := importTestSnapshot(t, wallet)
	path := writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{third.key: third.prefix(4, 4), peer.key: other.prefix(4, 4)})
	if _, err := wallet.ImportMLDSA44Cosigners(&dagconfig.MainnetParams, path); err == nil {
		t.Fatalf("imported a file with a differing peer pool")
	}
	if after := importTestSnapshot(t, wallet); !bytes.Equal(after, before) {
		t.Fatalf("a refused import changed the wallet:\nbefore %s\nafter  %s", before, after)
	}
}

// TestMLDSA44ImportLayouts covers wallets whose keys are all local and wallets with no mnemonic.
func TestMLDSA44ImportLayouts(t *testing.T) {
	a, b := newImportTestCosigner(t), newImportTestCosigner(t)
	t.Run("all local", func(t *testing.T) {
		wallet := importTestWallet(t, 2, a, b)
		wallet.MLDSA44Cosigners = map[string]*MLDSA44KeyPool{a.key: a.prefix(4, 4)}
		before := importTestSnapshot(t, wallet)
		importTestPool(t, wallet, writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{a.key: a.prefix(8, 8), b.key: b.prefix(4, 4)}), 0)
		if after := importTestSnapshot(t, wallet); !bytes.Equal(after, before) {
			t.Fatalf("the import changed local pools:\nbefore %s\nafter  %s", before, after)
		}
	})
	t.Run("watch-only", func(t *testing.T) {
		wallet := importTestWallet(t, 0, a, b)
		importTestPool(t, wallet, writeImportTestFile(t, wallet, map[string]*MLDSA44KeyPool{a.key: a.prefix(4, 4), b.key: b.prefix(4, 2)}), 2)
		assertImportTestChains(t, wallet, a, 4, 4)
		assertImportTestChains(t, wallet, b, 4, 2)
	})
}
