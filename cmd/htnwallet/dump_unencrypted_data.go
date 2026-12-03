package main

import (
	"bufio"
	"fmt"
	"os"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/keys"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/utils"

	"github.com/pkg/errors"
)

func dumpUnencryptedData(conf *dumpUnencryptedDataConfig) error {
	if !conf.Yes {
		err := confirmDump()
		if err != nil {
			return err
		}
	}

	keysFile, err := keys.ReadKeysFile(conf.NetParams(), conf.KeysFile)
	if err != nil {
		return err
	}

	if len(conf.Password) == 0 {
		conf.Password = keys.GetPassword("Password:")
	}
	if keysFile.IsImported() {
		return dumpImportedWallet(keysFile, conf.Password)
	}

	mnemonics, err := keysFile.DecryptMnemonics(conf.Password)
	if err != nil {
		return err
	}

	mnemonicPublicKeys := make(map[string]struct{})
	for i, mnemonic := range mnemonics {
		fmt.Printf("Mnemonic #%d:\n%s\n\n", i+1, mnemonic)
		publicKey, err := libhtnwallet.MasterPublicKeyFromMnemonic(conf.NetParams(), mnemonic, len(keysFile.ExtendedPublicKeys) > 1)
		if err != nil {
			return err
		}

		mnemonicPublicKeys[publicKey] = struct{}{}
	}

	i := 1
	for _, extendedPublicKey := range keysFile.ExtendedPublicKeys {
		if _, exists := mnemonicPublicKeys[extendedPublicKey]; exists {
			continue
		}

		fmt.Printf("Extended Public key #%d:\n%s\n\n", i, extendedPublicKey)
		i++
	}

	fmt.Printf("Minimum number of signatures: %d\n", keysFile.MinimumSignatures)
	fmt.Print(mldsa44BackupNotice(keysFile, conf.NetParams().Name))
	return nil
}

// mldsa44BackupNotice describes the extra data needed to restore an ML-DSA-44 multisig wallet.
func mldsa44BackupNotice(keysFile *keys.File, network string) string {
	if len(keysFile.ExtendedPublicKeys) < 2 || len(keysFile.MLDSA44Cosigners) == 0 {
		return ""
	}
	signingMode := "Schnorr"
	if keysFile.ECDSA {
		signingMode = "ECDSA"
	}
	return fmt.Sprintf("\nUse the same network (%s) and secp256k1 signing mode (%s) when restoring this wallet.\n"+
		"Restoring ML-DSA-44 multisig addresses requires public key hashes from every cosigner. "+
		"Keep a trusted export covering every cosigner and every used index on both key chains.\n"+
		"Create it with \"htnwallet %s --output <file>\". Refresh the export after growing or importing pools.\n"+
		"Restore the saved hashes with \"htnwallet %s --input <file>\". "+
		"An available mnemonic can regenerate its own cosigner's pool with \"htnwallet %s --count <n>\".\n",
		network, signingMode, exportMLDSA44KeysSubCmd, importMLDSA44KeysSubCmd, generateMLDSA44KeysSubCmd)
}

func dumpImportedWallet(keysFile *keys.File, password string) error {
	secret, err := keysFile.DecryptImportedSecret(password)
	if err != nil {
		return err
	}

	switch keysFile.Imported.Type {
	case libhtnwallet.ImportedKeyTypePrivateKey:
		fmt.Printf("Private key:\n%s\n\n", secret)
	case libhtnwallet.ImportedKeyTypeHTNWebWallet:
		fmt.Printf("Web wallet secret (%d imported keys):\n%s\n\n", len(keysFile.Imported.Keys), secret)
	default:
		fmt.Printf("Imported %s secret:\n%s\n\n", keysFile.Imported.Type, secret)
	}
	return nil
}

func confirmDump() error {
	reader := bufio.NewReader(os.Stdin)
	fmt.Printf("This operation will print your unencrypted keys on the screen. Anyone that sees this information " +
		"will be able to steal your funds. Are you sure you want to proceed (y/N)? ")
	line, err := utils.ReadLine(reader)
	if err != nil {
		return err
	}

	fmt.Println()

	if string(line) != "y" {
		return errors.Errorf("Dump aborted by user")
	}

	return nil
}
