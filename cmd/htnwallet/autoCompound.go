package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/client"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/pb"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/keys"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet/bip32"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/utils"
	"github.com/pkg/errors"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// compoundBroadcastFailure returns what to tell the user about a refused compound broadcast, and how
// long to wait before the next attempt.
//
// The node allows each address a number of compound transactions per minute. A compound refused over
// that limit used to print "backing off for 30s" and then not wait at all: the next attempt came with
// the next tick, as little as six seconds later, into the same limit.
func compoundBroadcastFailure(err error) (message string, backoff time.Duration) {
	errString := err.Error()
	switch {
	case strings.Contains(errString, "Compound transaction rate limit exceeded"):
		return "RATE LIMITED, backing off for 30s", 30 * time.Second
	case strings.Contains(errString, "already spent by transaction"):
		return "COMPOUND INPUTS WENT STALE, refreshing UTXOs and retrying in 5s", 5 * time.Second
	default:
		return fmt.Sprintf("COMPOUND SUBMIT FAILED, backing off for 30s, err: %s", err), 30 * time.Second
	}
}

func autoCompound(conf *autoCompoundConfig) error {
	if conf.CompoundRate < 6 {
		conf.CompoundRate = 60
	}
	tickerSecond := time.Duration(conf.CompoundRate) * time.Second
	fmt.Printf("Hoosat Auto-Compounder STARTED → 1 compound tx every %d seconds\n", int(tickerSecond.Seconds()))

	// === Load keys ===
	keysFile, err := keys.ReadKeysFile(conf.NetParams(), conf.KeysFile)
	if err != nil {
		return errors.Wrap(err, "reading keys file")
	}

	if len(keysFile.ExtendedPublicKeys) > len(keysFile.EncryptedMnemonics) {
		return errors.New("multisig wallet detected but not all private keys present")
	}

	if len(conf.Password) == 0 {
		conf.Password = keys.GetPassword("Enter wallet password: ")
	}

	mnemonics, importedKeys, err := keysFile.DecryptSigningKeys(conf.NetParams(), conf.Password)
	if err != nil {
		return errors.Wrap(err, "wrong password")
	}

	// === Connect to htnwallet daemon ===
	daemonClient, tearDown, err := client.Connect(conf.DaemonAddress)
	if err != nil {
		return errors.Wrap(err, "connecting to htnwallet daemon")
	}
	defer tearDown()

	ticker := time.NewTicker(tickerSecond)
	defer ticker.Stop()

	if err := compoundOnce(conf, daemonClient, mnemonics, importedKeys, keysFile.ECDSA); err != nil {
		fmt.Printf("[%s] compound failed: %v\n", time.Now().Format("15:04:05"), err)
	}
	for {
		<-ticker.C
		if err := compoundOnce(conf, daemonClient, mnemonics, importedKeys, keysFile.ECDSA); err != nil {
			fmt.Printf("[%s] compound failed: %v\n", time.Now().Format("15:04:05"), err)
			continue
		}
	}
}

func compoundOnce(
	conf *autoCompoundConfig,
	client pb.HtnwalletdClient,
	mnemonics []string,
	importedKeys map[string]*bip32.ExtendedKey,
	ecdsa bool,
) error {
	ctx, cancel := context.WithTimeout(context.Background(), daemonTimeout)
	defer cancel()

	// 1. Create unsigned tx
	//
	// Always ask for an existing change address. A compound pays everything to the destination, so it
	// has no use for a fresh one, and a daemon that allocated one per compound would walk the internal
	// index past the ML-DSA-44 key pool after as many compounds as the pool has keys.
	var trailers metadata.MD
	resp, err := client.CreateUnsignedCompoundTransaction(ctx, &pb.CreateUnsignedCompoundTransactionRequest{
		From:                     conf.FromAddresses,
		Address:                  conf.ToAddress,
		UseExistingChangeAddress: true,
		Limit:                    &conf.Limit,
	}, grpc.Trailer(&trailers))
	if err != nil {
		fmt.Printf("[%s] NOTHING TO COMPOUND → Error: %s, backing off for 5m\n", time.Now().Format("15:04:05"), err)
		time.Sleep(5 * time.Minute)
		return nil
	}

	if len(resp.UnsignedTransactions) == 0 {
		fmt.Printf("[%s] NOTHING TO COMPOUND, backing off for 5m\n", time.Now().Format("15:04:05"))
		time.Sleep(5 * time.Minute)
		return nil
	}

	// 2. Sign every transaction the daemon produced, not just the first.
	//
	// The daemon returns a list. It used to return [split_1 ... split_N, mergeTx] for a compound over
	// the standard mass, where only mergeTx paid the requested address, so taking just the first
	// transaction moved the coins to the change address instead. Today a compound is always one
	// transaction within the standard mass - chained transactions are not accepted by nodes, whose
	// mempools refuse inputs younger than their minimum input age - but signing all of them keeps
	// this correct whatever the daemon returns.
	signedTxs := make([][]byte, len(resp.UnsignedTransactions))
	for i, unsignedTx := range resp.UnsignedTransactions {
		signedTx, err := libhtnwallet.SignWithImportedKeys(conf.NetParams(), mnemonics, importedKeys, unsignedTx, ecdsa)
		if err != nil {
			return errors.Wrapf(err, "signing failed for transaction %d of %d", i+1, len(resp.UnsignedTransactions))
		}
		signedTxs[i] = signedTx
	}

	// 3. Broadcast
	bctx, bcancel := context.WithTimeout(context.Background(), daemonTimeout)
	defer bcancel()
	isHighPriority := false

	bresp, err := client.Broadcast(bctx, &pb.BroadcastRequest{
		Transactions:   signedTxs,
		AllowOrphan:    false,
		IsHighPriority: &isHighPriority,
	})
	if err != nil {
		message, backoff := compoundBroadcastFailure(err)
		fmt.Printf("[%s] %s\n", time.Now().Format("15:04:05"), message)
		time.Sleep(backoff)
		return nil
	}

	// 4. Success
	for _, notice := range trailers.Get(utils.CompoundSkipTrailer) {
		fmt.Printf("[%s] %s\n", time.Now().Format("15:04:05"), notice)
	}
	for _, txid := range bresp.TxIDs {
		fmt.Printf("[%s] COMPOUNDED → https://explorer-eu.hoosat.network/txs/%s\n",
			time.Now().Format("15:04:05"), txid)
	}

	return nil
}
