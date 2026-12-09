package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/client"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/pb"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/server"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/keys"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet/bip32"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet/serialization"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/utils"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/consensushashing"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/constants"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/subnetworks"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/txscript"
	"github.com/HoosatNetwork/HTND/v2/util"
	"github.com/pkg/errors"
)

// Long enough for a block on a busy network and the compound rate limit; the daemon re-submits after that.
const protectReadoutTimeout = 10 * time.Minute

const protectReservationNotice = "If a transaction was created but not accepted, its inputs may stay reserved until a refresh after 60 minutes, or a daemon restart."

// The IO and clock belong to one run, so tests need neither a terminal nor a network daemon.
type protectRun struct {
	conf           *protectConfig
	keysFile       *keys.File
	daemon         pb.HtnwalletdClient
	input          io.Reader
	output         io.Writer
	sleep          func(time.Duration)
	now            func() time.Time
	readoutTimeout time.Duration
	protectedP2SH  map[string]bool
	miningRewards  bool
}

func protect(conf *protectConfig) error {
	keysFile, err := keys.ReadKeysFile(conf.NetParams(), conf.KeysFile)
	if err != nil {
		return protectRefusal(err)
	}
	if err := protectCheckKeys(keysFile); err != nil {
		return err
	}
	daemonClient, tearDown, err := client.Connect(conf.DaemonAddress)
	if err != nil {
		return protectRefusal(err)
	}
	defer tearDown()
	return protectWithClient(conf, keysFile, daemonClient)
}

func protectWithClient(conf *protectConfig, keysFile *keys.File, daemonClient pb.HtnwalletdClient) error {
	run := &protectRun{conf: conf, keysFile: keysFile, daemon: daemonClient,
		input: os.Stdin, output: os.Stdout, sleep: time.Sleep, now: time.Now, readoutTimeout: protectReadoutTimeout}
	return run.run()
}

func protectRefusal(err error) error {
	return errors.Errorf("%s\nNothing was moved.", err)
}

func protectCheckKeys(keysFile *keys.File) error {
	var refusal string
	switch {
	case len(keysFile.ExtendedPublicKeys) > 1:
		refusal = "protect does not handle multisig wallets: an ML-DSA-44 multisig address needs every cosigner's keys and agreement. Use create-unsigned-transaction, sign and broadcast with your cosigners."
	case keysFile.IsImported():
		refusal = "This wallet was imported from a private key or a web wallet and holds no ML-DSA-44 keys. Create a new wallet in a new file with htnwallet create --keys-file <new-file>, take an ML-DSA-44 address from it, then send your coins to that address from this wallet."
	case len(keysFile.EncryptedMnemonics) == 0:
		refusal = "This keys file holds no mnemonic, so it cannot sign. Run protect with the keys file that holds the mnemonic."
	case keysFile.MLDSA44.Size() == 0:
		refusal = "This wallet has no ML-DSA-44 keys yet. Stop the daemon and run htnwallet generate-mldsa44-keys."
	}
	if refusal != "" {
		return protectRefusal(errors.New(refusal))
	}
	return nil
}

// run expects a keys file that passed protectCheckKeys; protect checks it before connecting.
func (r *protectRun) run() error {
	r.protectedP2SH = make(map[string]bool)
	for _, hashes := range [][][]byte{r.keysFile.MLDSA44.ExternalPublicKeyHashes, r.keysFile.MLDSA44.InternalPublicKeyHashes} {
		for _, hash := range hashes {
			address, err := libhtnwallet.MLDSA44ScriptHashAddress(r.conf.NetParams(), hash)
			if err != nil {
				return protectRefusal(err)
			}
			r.protectedP2SH[address.String()] = true
		}
	}
	coins, secp256k1Checked, err := r.checkDaemonWallet()
	if err != nil {
		return protectRefusal(err)
	}
	balance, err := r.balance(context.Background())
	if err != nil {
		return protectRefusal(err)
	}
	plan, err := r.classify(balance)
	if err != nil {
		return protectRefusal(err)
	}
	// The balance can show Schnorr or ECDSA HTN that the listing did not (a partial listing, or a coin arriving in
	// between): only a secp256k1 address tells a Schnorr wallet from an ECDSA one of the same mnemonic.
	if !secp256k1Checked && plan.available+plan.pending > 0 {
		if err := r.checkReceiveAddress(); err != nil {
			return protectRefusal(err)
		}
	}
	if plan.available == 0 {
		if plan.pending == 0 {
			fmt.Fprintln(r.output, "Nothing to protect: no HTN on Schnorr or ECDSA addresses.")
		} else {
			fmt.Fprintf(r.output, "Nothing to move now: %s HTN on Schnorr or ECDSA addresses is not old enough to spend. Run protect again later.\n", protectAmount(plan.pending))
		}
		return nil
	}
	r.printPlan(plan, coins)
	if !r.conf.Yes {
		fmt.Fprint(r.output, "Move now (y/N)? ")
		line, err := utils.ReadLine(bufio.NewReader(r.input))
		fmt.Fprintln(r.output)
		if err != nil || line != "y" {
			return nil
		}
	}
	password := r.conf.Password
	if password == "" {
		password = keys.GetPassword("Password:")
	}
	mnemonics, importedKeys, err := r.keysFile.DecryptSigningKeys(r.conf.NetParams(), password)
	if err != nil {
		return protectRefusal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), daemonTimeout)
	response, err := r.daemon.NewAddress(ctx, &pb.NewAddressRequest{AddressType: pb.AddressType_ADDRESS_TYPE_MLDSA44})
	cancel()
	if err != nil {
		return protectRefusal(errors.Wrap(err, "protect refused"))
	}
	target := response.Address
	index, err := r.checkOwnership(target, mnemonics)
	if err != nil {
		return protectRefusal(errors.Errorf("Ownership check failed for %s: %s. Check that the daemon runs on the same keys file (--keys-file).", target, err))
	}
	fmt.Fprintf(r.output, "New ML-DSA-44 address: %s  (receive index %d)\nOwnership check passed: this wallet's mnemonic signs for %s\n", target, index, target)
	sign := func(unsigned []byte) ([]byte, error) {
		return libhtnwallet.SignWithImportedKeys(r.conf.NetParams(), mnemonics, importedKeys, unsigned, r.keysFile.ECDSA)
	}
	sent, lastErr, stopped := r.move(plan.from, target, sign)
	return r.readout(target, sent, lastErr, stopped)
}

// protectTransaction is a transaction this run broadcast. Every output pays the target (checkTransaction).
type protectTransaction struct {
	id        string
	outputs   []uint64 // value by output index
	unknown   bool     // the broadcast reply was lost: it may or may not have been submitted
	duplicate bool     // acknowledged by the node's duplicate reply, which creates no rebroadcast record in the daemon
}

func (t protectTransaction) amount() uint64 {
	var amount uint64
	for _, value := range t.outputs {
		amount += value
	}
	return amount
}

// The plan and "nothing to protect" describe the daemon's wallet, which need not be the one --keys-file names.
// Before either is attributed to this keys file, protect checks one address of the daemon's wallet against this
// keys file's public keys: the address of the first Schnorr or ECDSA coin the daemon lists, at the path the daemon
// gives for it, or, for a wallet without such coins, its first receive address. A coin's path works for every index,
// including ones the keys file does not record as used (receive index 0 or change after a restore). A wallet whose
// coins are all on ML-DSA-44 addresses is checked by its first coin: that proves the mnemonic, but not the
// signature type, since a Schnorr and an ECDSA wallet of one mnemonic share their ML-DSA-44 addresses; run checks
// the receive address too if it finds Schnorr or ECDSA HTN after all. Addresses do not tell networks with one
// address prefix apart, and the daemon reports no network. The ownership check of the target still follows before
// signing. The listing is returned for the plan, with whether a secp256k1 address was checked.
func (r *protectRun) checkDaemonWallet() (*pb.GetUTXOsResponse, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), daemonTimeout)
	coins, err := r.daemon.GetUTXOs(ctx, &pb.GetUTXOsRequest{})
	cancel()
	if err != nil {
		return nil, false, err
	}
	if len(coins.Utxos) == 0 {
		return coins, true, r.checkReceiveAddress()
	}
	coin, secp256k1 := coins.Utxos[0], false
	for _, listed := range coins.Utxos {
		if !r.protectedAddress(listed.Address) {
			coin, secp256k1 = listed, true
			break
		}
	}
	owned, err := r.keysFile.OwnsAddressAt(r.conf.NetParams(), coin.DerivationPath, coin.Address)
	if err != nil {
		return nil, false, err
	}
	if !owned {
		return nil, false, errors.Errorf("Could not verify the selected wallet: the wallet daemon at %s runs on a different wallet "+
			"(it lists a coin on %s at %s, which this keys file does not derive there). Start the daemon with this "+
			"--keys-file, or point --daemonaddress at the daemon that uses it.", r.conf.DaemonAddress, coin.Address, coin.DerivationPath)
	}
	return coins, secp256k1, nil
}

// protectedAddress reports whether address is an ML-DSA-44 address of this wallet's kind: native, or one of this
// keys file's ML-DSA-44 P2SH addresses.
func (r *protectRun) protectedAddress(address string) bool {
	decoded, err := util.DecodeAddress(address, r.conf.NetParams().Prefix)
	if err != nil {
		return false
	}
	_, native := decoded.(*util.AddressPublicKeyHashMLDSA44)
	return native || r.protectedP2SH[decoded.String()]
}

// checkReceiveAddress compares the daemon's first receive address with this keys file's.
func (r *protectRun) checkReceiveAddress() error {
	ctx, cancel := context.WithTimeout(context.Background(), daemonTimeout)
	shown, err := r.daemon.ShowAddresses(ctx, &pb.ShowAddressesRequest{AddressType: pb.AddressType_ADDRESS_TYPE_P2PK})
	cancel()
	if err != nil {
		return err
	}
	own, err := libhtnwallet.AddressWithSingleSigAddressType(r.conf.NetParams(), r.keysFile.ExtendedPublicKeys, r.keysFile.MinimumSignatures,
		libhtnwallet.WalletAddressPath(false, r.keysFile.CosignerIndex, libhtnwallet.ExternalKeychain, 1), r.keysFile.ECDSA, libhtnwallet.SingleSigAddressTypeP2PK)
	if err != nil {
		return err
	}
	switch {
	case len(shown.Address) == 0:
		// A restored wallet's receive counter can be unset, and the node can cap the listing to ML-DSA-44 coins. A
		// new receive address is then the one secp256k1 address protect can compare without a coin's path.
		return errors.Errorf("Could not verify the selected wallet: the wallet daemon at %s listed no Schnorr or ECDSA coin "+
			"(the node may cap the listing) and has no receive address yet, so protect cannot check that it runs on this "+
			"keys file with the same signature type. Run htnwallet new-address --daemonaddress %s once, then run protect again.",
			r.conf.DaemonAddress, r.conf.DaemonAddress)
	case shown.Address[0] != own.String():
		return errors.Errorf("Could not verify the selected wallet: the wallet daemon at %s runs on a different wallet "+
			"(its first receive address is %s, this keys file's is %s). Start the daemon with this --keys-file, or point "+
			"--daemonaddress at the daemon that uses it.", r.conf.DaemonAddress, shown.Address[0], own)
	}
	return nil
}

func (r *protectRun) checkOwnership(target string, mnemonics []string) (uint32, error) {
	address, err := util.DecodeAddress(target, r.conf.NetParams().Prefix)
	if err != nil {
		return 0, err
	}
	if _, ok := address.(*util.AddressPublicKeyHashMLDSA44); !ok {
		return 0, errors.New("the target is not an ML-DSA-44 P2PKH address")
	}
	for index := uint32(0); ; index++ {
		hash, ok := r.keysFile.MLDSA44.PublicKeyHash(libhtnwallet.ExternalKeychain, index)
		if !ok {
			return 0, errors.New("the address is outside this wallet's external ML-DSA-44 pool")
		}
		if bytes.Equal(hash, address.ScriptAddress()) {
			if len(mnemonics) != 1 {
				return 0, errors.New("expected one signing mnemonic")
			}
			return index, libhtnwallet.MLDSA44CheckOwnership(mnemonics[0], libhtnwallet.MLDSA44DerivationPath(libhtnwallet.ExternalKeychain, index), hash)
		}
	}
}

type protectBalance struct {
	from                          []string
	addresses                     []*pb.AddressBalances
	available, pending, protected uint64
}

func (r *protectRun) classify(balance *pb.GetBalanceResponse) (*protectBalance, error) {
	result := &protectBalance{}
	for _, entry := range balance.AddressBalances {
		address, err := util.DecodeAddress(entry.Address, r.conf.NetParams().Prefix)
		if err != nil {
			return nil, err
		}
		_, native := address.(*util.AddressPublicKeyHashMLDSA44)
		if native || r.protectedP2SH[address.String()] {
			result.protected += entry.Available + entry.Pending
			continue
		}
		if entry.Available == 0 && entry.Pending == 0 {
			continue
		}
		result.available += entry.Available
		result.pending += entry.Pending
		result.addresses = append(result.addresses, entry)
	}
	sort.Slice(result.addresses, func(i, j int) bool { return result.addresses[i].Address < result.addresses[j].Address })
	for _, entry := range result.addresses {
		result.from = append(result.from, entry.Address)
	}
	return result, nil
}

// Integer arithmetic: utils.FomatHSAT goes through float64 and can be a sompi off above 2^53 sompi.
func protectAmount(amount uint64) string {
	return fmt.Sprintf("%d.%08d", amount/constants.SompiPerHoosat, amount%constants.SompiPerHoosat)
}

func (r *protectRun) printPlan(plan *protectBalance, coins *pb.GetUTXOsResponse) {
	listed := make(map[string]uint64)
	counts := make(map[string]int)
	unprotected := make(map[string]bool, len(plan.from))
	for _, address := range plan.from {
		unprotected[address] = true
	}
	for _, coin := range coins.Utxos {
		listed[coin.Address] += coin.GetUtxoEntry().GetAmount()
		counts[coin.Address]++
		if unprotected[coin.Address] && coin.GetUtxoEntry().GetIsCoinbase() {
			r.miningRewards = true
		}
	}
	var value uint64
	var count int
	fmt.Fprintln(r.output, "Not protected by ML-DSA-44 (Schnorr or ECDSA addresses):")
	for _, entry := range plan.addresses {
		fmt.Fprintf(r.output, "  %s  %s available  %s pending\n", entry.Address, protectAmount(entry.Available), protectAmount(entry.Pending))
		value += listed[entry.Address]
		count += counts[entry.Address]
	}
	addressWord := "addresses"
	if len(plan.from) == 1 {
		addressWord = "address"
	}
	fmt.Fprintf(r.output, "Not protected, total: %s HTN available, %s HTN pending, on %d %s, %d coins listed\nProtected by ML-DSA-44: %s HTN (never moved by this command)\n\n",
		protectAmount(plan.available), protectAmount(plan.pending), len(plan.from), addressWord, count, protectAmount(plan.protected))
	if value < plan.available+plan.pending {
		fmt.Fprintf(r.output, "The node listed only part of these coins (%d of them). protect moves what it can see; run it again afterwards.\n", count)
	}
	fmt.Fprintf(r.output, "Plan: move the %s HTN available now on these addresses to a new ML-DSA-44 address of this wallet,\nin as many transactions as the standard mass limit needs. Each pays the wallet's normal fee.\nConfirming covers these addresses, not only this amount: coins on them that become spendable, and\npayments that arrive on them, during the run can move too and pay their fees as well.\n", protectAmount(plan.available))
}

var (
	errProtectRateLimit  = errors.New("stopped after 10 consecutive rate-limit refusals")
	errProtectSmallCoins = errors.New("remaining coins cannot pay their fee and leave an output above the dust limit")
	errProtectNoneLeft   = errors.New("no spendable coins left when the last transaction was built")
)

// The normal end of a run: both builders found nothing spendable. Coins the balance still counts afterwards may
// have matured during the run or be reserved for an unmined transaction; the readout does not guess which.
func protectNoneLeft(compoundErr, sendErr error) bool {
	return strings.Contains(compoundErr.Error(), "no spendable UTXOs for compounding") &&
		strings.Contains(sendErr.Error(), "couldn't find funds to spend")
}

// Only the builders' funding/dust failures justify saying the remaining coins cannot move.
// A real compound failure must not be hidden by a funding error from the fallback.
func protectOnlySmallCoins(compoundErr, sendErr error) bool {
	compound := compoundErr.Error()
	send := sendErr.Error()
	return (strings.Contains(compound, "need at least 2 UTXOs to compound") ||
		strings.Contains(compound, "no funded, standard-mass compound of at least 2 inputs with a non-dust output could be built from the selected coins") ||
		strings.Contains(compound, "not enough funds: total ")) &&
		(strings.Contains(send, "Insufficient funds for send all:") ||
			(strings.Contains(send, "send all would pay ") && strings.Contains(send, "below the relay dust threshold")))
}

// move stops after every ambiguous broadcast error. Only an explicit rate-limit rejection is retried.
// A create error is expected at the end of compounding; the readout decides whether funds remain.
func (r *protectRun) move(from []string, target string, sign func([]byte) ([]byte, error)) (sent []protectTransaction, lastErr error, stopped bool) {
	count, refusals := 0, 0
	announced := make(map[string]bool)
	// One outcome per transaction: a builder can hand back one this run already submitted.
	recorded := make(map[string]bool)
	record := func(transaction protectTransaction) {
		if !recorded[transaction.id] {
			recorded[transaction.id] = true
			sent = append(sent, transaction)
		}
	}
	sources := make(map[string]bool, len(from))
	for _, address := range from {
		sources[address] = true
	}
	for {
		ctx, cancel := context.WithTimeout(context.Background(), daemonTimeout)
		// The plan lists addresses, not keys: coins on another form of a listed key's address stay where they are.
		compound, err := r.daemon.CreateUnsignedCompoundTransaction(ctx, &pb.CreateUnsignedCompoundTransactionRequest{
			Address: target, From: from, UseExistingChangeAddress: true, Limit: &r.conf.Limit, ExactFromAddresses: true})
		cancel()
		var unsigned [][]byte
		last := err != nil
		if last {
			compoundErr := err
			ctx, cancel = context.WithTimeout(context.Background(), daemonTimeout)
			response, err := r.daemon.CreateUnsignedTransactions(ctx, &pb.CreateUnsignedTransactionsRequest{
				Address: target, From: from, IsSendAll: true, UseExistingChangeAddress: true, Limit: &r.conf.Limit,
				ExactFromAddresses: true})
			cancel()
			if err != nil {
				failure := errors.Wrapf(err, "compound: %s; send-all", compoundErr)
				if protectOnlySmallCoins(compoundErr, err) {
					return sent, errors.Wrap(errProtectSmallCoins, failure.Error()), false
				}
				if protectNoneLeft(compoundErr, err) {
					return sent, errors.Wrap(errProtectNoneLeft, failure.Error()), false
				}
				return sent, failure, false
			}
			unsigned = response.UnsignedTransactions
		} else {
			unsigned = compound.UnsignedTransactions
		}
		if len(unsigned) == 0 {
			return sent, errors.New("daemon returned no transactions"), true
		}
		retry := false
		for _, transaction := range unsigned {
			inputs, amount, fee, err := r.checkTransaction(transaction, target, sources)
			if err != nil {
				return sent, err, true
			}
			signed, err := sign(transaction)
			if err != nil {
				return sent, errors.Wrap(err, "failed to sign the transaction"), true
			}
			// The readout recognises this run's coins on the target by these outpoints.
			extracted, err := libhtnwallet.ExtractTransaction(signed, r.keysFile.ECDSA)
			if err != nil {
				return sent, errors.Wrap(err, "failed to read the signed transaction"), true
			}
			broadcast := protectTransaction{id: consensushashing.TransactionID(extracted).String()}
			for _, output := range extracted.Outputs {
				broadcast.outputs = append(broadcast.outputs, output.Value)
			}
			// The ID is out before the first attempt, so an interrupted run still shows what may have been sent.
			// A rebuild after a rate-limit refusal that yields the same transaction is not listed again.
			if !announced[broadcast.id] {
				announced[broadcast.id] = true
				count++
				fmt.Fprintf(r.output, "Transaction %d: %d coins, %s HTN, fee %s HTN, id %s\n", count, inputs, protectAmount(amount), protectAmount(fee), broadcast.id)
			}
			ctx, cancel := context.WithTimeout(context.Background(), daemonTimeout)
			reply, err := r.daemon.Broadcast(ctx, &pb.BroadcastRequest{Transactions: [][]byte{signed}})
			cancel()
			if err != nil {
				message, backoff := compoundBroadcastFailure(err)
				if message == "RATE LIMITED, backing off for 30s" {
					refusals++
					if refusals >= 10 {
						return sent, errors.Wrap(errProtectRateLimit, err.Error()), false
					}
					fmt.Fprintln(r.output, message)
					r.sleep(backoff)
					retry = true
					break
				}
				inMempool := strings.Contains(err.Error(), "is already in the mempool")
				switch {
				case inMempool && strings.Contains(err.Error(), "transaction "+broadcast.id+" is already in the mempool"):
					// The node holds this very transaction. The daemon treated the reply as a refusal and released
					// the inputs, so a rebuild could spend them again: stop here.
					broadcast.duplicate = true
					record(broadcast)
					fmt.Fprintln(r.output, "  accepted: the node already has it in its mempool")
				case !inMempool && (strings.Contains(strings.ToLower(err.Error()), "rejected transaction") || strings.Contains(err.Error(), "already spent by transaction")):
					// An explicit refusal: the transaction was not submitted.
				default:
					// Any other error, or a mempool reply about another transaction, may come before or after the
					// daemon submitted it.
					broadcast.unknown = true
					record(broadcast)
					fmt.Fprintln(r.output, "  outcome unknown: the daemon answered with an error that does not say whether it was submitted")
				}
				return sent, err, true
			}
			if len(reply.GetTxIDs()) != 1 || reply.GetTxIDs()[0] != broadcast.id {
				broadcast.unknown = true
				record(broadcast)
				fmt.Fprintf(r.output, "  outcome unknown: the daemon acknowledged %s, not this transaction\n", strings.Join(reply.GetTxIDs(), ", "))
				return sent, errors.New("the daemon's reply named another transaction"), true
			}
			refusals = 0
			record(broadcast)
			fmt.Fprintln(r.output, "  accepted")
		}
		if last && !retry {
			return sent, nil, false
		}
	}
}

// Check the returned transaction as well as the request, without trusting the daemon: the mnemonic must never
// sign a protected input, an input outside the addresses the plan listed, a payment to any address other than
// the target whose ownership was just proved, or a fee above what the wallet daemon pays.
func (r *protectRun) checkTransaction(unsigned []byte, target string, sources map[string]bool) (int, uint64, uint64, error) {
	transaction, err := serialization.DeserializePartiallySignedTransaction(unsigned)
	if err != nil {
		return 0, 0, 0, err
	}
	address, err := util.DecodeAddress(target, r.conf.NetParams().Prefix)
	if err != nil {
		return 0, 0, 0, err
	}
	script, err := txscript.PayToAddrScript(address)
	if err != nil {
		return 0, 0, 0, err
	}
	// The user approved a plain payment: a data subnetwork, gas or payload would sign more than that.
	if transaction.Tx.SubnetworkID != subnetworks.SubnetworkIDNative || transaction.Tx.Gas != 0 || len(transaction.Tx.Payload) != 0 {
		return 0, 0, 0, errors.New("protect refused a transaction that is not a plain payment")
	}
	// Both builders return one output to the target and no lock time. An extra output would add mass, and so room
	// under the fee cap, without changing the amounts. (The deserializer already requires one signed input per input.)
	if len(transaction.Tx.Outputs) != 1 || transaction.Tx.LockTime != 0 {
		return 0, 0, 0, errors.New("protect refused a transaction that is not a plain payment")
	}
	var inputValue, outputValue uint64
	for i, input := range transaction.PartiallySignedInputs {
		if libhtnwallet.IsMLDSA44Input(input) {
			return 0, 0, 0, errors.New("protect refused an ML-DSA-44 input")
		}
		// A local signature commits to the input's previous script and value, so the source and fee checks below
		// hold for what is signed here. A signature the daemon supplied commits to nothing protect checked.
		for _, pair := range input.PubKeySignaturePairs {
			if len(pair.Signature) != 0 {
				return 0, 0, 0, errors.New("protect refused an input that is already signed")
			}
		}
		if i < len(transaction.Tx.Inputs) && len(transaction.Tx.Inputs[i].SignatureScript) != 0 {
			return 0, 0, 0, errors.New("protect refused an input that is already signed")
		}
		// Only a single-sig input with this wallet's key at its path gets a local signature: a lower threshold
		// or another key would let it pass unsigned by this wallet.
		if input.MinimumSignatures != 1 || len(input.PubKeySignaturePairs) != 1 {
			return 0, 0, 0, errors.New("protect refused an input that is not single-signature")
		}
		accountKey, err := bip32.DeserializeExtendedKey(r.keysFile.ExtendedPublicKeys[0])
		if err != nil {
			return 0, 0, 0, err
		}
		inputKey, err := accountKey.DeriveFromPath(input.DerivationPath)
		if err != nil || input.PubKeySignaturePairs[0].ExtendedPublicKey != inputKey.String() {
			return 0, 0, 0, errors.New("protect refused an input whose key this wallet does not derive at its path")
		}
		_, source, err := txscript.ExtractScriptPubKeyAddress(input.PrevOutput.ScriptPublicKey, r.conf.NetParams())
		if err != nil || source == nil || !sources[source.String()] {
			return 0, 0, 0, errors.New("protect refused an input that is not on an address the plan listed")
		}
		// Amounts come from the daemon: refuse any that cannot be valid rather than let a sum wrap.
		if input.PrevOutput.Value > constants.MaxSompi-inputValue {
			return 0, 0, 0, errors.New("protect refused invalid transaction amounts")
		}
		inputValue += input.PrevOutput.Value
	}
	for _, output := range transaction.Tx.Outputs {
		if !output.ScriptPublicKey.Equal(script) {
			return 0, 0, 0, errors.New("protect refused an output that does not pay the verified target")
		}
		if output.Value > constants.MaxSompi-outputValue {
			return 0, 0, 0, errors.New("protect refused invalid transaction amounts")
		}
		outputValue += output.Value
	}
	if outputValue == 0 || outputValue > inputValue {
		return 0, 0, 0, errors.New("protect refused invalid transaction amounts")
	}
	// The daemon pays 10,000 sompi per input, or the relay minimum for this transaction's signed mass if that is
	// more. The same calculation on the returned transaction gives the most it may pay.
	maximumFee, err := server.PaymentFee(r.conf.NetParams(), r.keysFile.ECDSA, r.keysFile.MinimumSignatures, transaction)
	if err != nil {
		return 0, 0, 0, err
	}
	if inputValue-outputValue > maximumFee {
		return 0, 0, 0, errors.Errorf("protect refused a fee of %s HTN, above the wallet daemon's %s HTN for this transaction",
			protectAmount(inputValue-outputValue), protectAmount(maximumFee))
	}
	return len(transaction.Tx.Inputs), outputValue, inputValue - outputValue, nil
}

// protectArrived sums this run's outputs listed on the target and names the transactions with an output not listed.
func protectArrived(coins *pb.GetUTXOsResponse, target string, sent []protectTransaction) (received uint64, unseen []string) {
	listed := make(map[string]bool)
	for _, coin := range coins.Utxos {
		if coin.Address == target && coin.Outpoint != nil {
			listed[fmt.Sprintf("%s:%d", coin.Outpoint.TransactionId, coin.Outpoint.Index)] = true
		}
	}
	for _, transaction := range sent {
		complete := true
		for index, value := range transaction.outputs {
			if listed[fmt.Sprintf("%s:%d", transaction.id, index)] {
				received += value
			} else {
				complete = false
			}
		}
		if !complete {
			unseen = append(unseen, transaction.id)
		}
	}
	return received, unseen
}

const protectPollInterval = 10 * time.Second

// The final observation starts this long before the end of the wait, so its two RPCs have that long to answer
// unless the process wakes late. Earlier polls must end by then.
const protectFinalAllowance = 30 * time.Second

// The last poll starts this long before the end of the wait, so the wait's last interval is observed too.
const protectLastPollBudget = 5 * time.Second

func (r *protectRun) poll(timeout time.Duration) (*protectBalance, *pb.GetUTXOsResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	balance, err := r.daemon.GetBalance(ctx, &pb.GetBalanceRequest{})
	if err != nil {
		return nil, nil, err
	}
	classified, err := r.classify(balance)
	if err != nil {
		return nil, nil, err
	}
	coins, err := r.daemon.GetUTXOs(ctx, &pb.GetUTXOsRequest{})
	return classified, coins, err
}

func (r *protectRun) balance(parent context.Context) (*pb.GetBalanceResponse, error) {
	ctx, cancel := context.WithTimeout(parent, daemonTimeout)
	defer cancel()
	return r.daemon.GetBalance(ctx, &pb.GetBalanceRequest{})
}

// A balance increase on the target is no evidence for this run: another payment can raise it and a spend can
// hide an arrival. The readout counts only this run's outpoints listed on the target, so a coin of this run
// spent before it was seen stays unconfirmed. Balances give the totals. The listing and the balances are two
// snapshots of what the node serves, so the readout reports what they show and draws no conclusion beyond it.
func (r *protectRun) readout(target string, sent []protectTransaction, lastErr error, stopped bool) error {
	var moved uint64
	var acknowledged, unknown []protectTransaction
	for _, transaction := range sent {
		if transaction.unknown {
			unknown = append(unknown, transaction)
			continue
		}
		acknowledged = append(acknowledged, transaction)
		moved += transaction.amount()
	}
	if len(sent) > 0 {
		fmt.Fprintf(r.output, "Waiting up to %d minutes for this run's outputs to be listed on the target...\n", int(r.readoutTimeout/time.Minute))
	}
	deadline := r.now().Add(r.readoutTimeout)
	var final *protectBalance
	var received, lastReceived uint64
	_, unseen := protectArrived(&pb.GetUTXOsResponse{}, target, acknowledged)
	var coins *pb.GetUTXOsResponse
	var readErr error
	finalStart := deadline.Add(-protectFinalAllowance)
	for {
		// Every poll fits in what is left of the advertised wait, so a stalled RPC cannot extend it, and none starts
		// once the wait is over (a late wake). A poll before the final observation must end when it starts, so a
		// slow one cannot take its place.
		remaining := deadline.Sub(r.now())
		if remaining <= 0 {
			break
		}
		budget, early := remaining, r.now().Before(finalStart)
		if early {
			budget = finalStart.Sub(r.now())
		}
		classified, listed, err := r.poll(budget)
		if err != nil {
			// A failed poll ends nothing: the last successful listing stands, and polling goes on while time remains.
			readErr = err
		} else {
			final, coins, readErr = classified, listed, nil
			received, unseen = protectArrived(coins, target, acknowledged)
			_, missing := protectArrived(coins, target, sent)
			if received != lastReceived && received < moved {
				fmt.Fprintf(r.output, "  %s of %s HTN listed\n", protectAmount(received), protectAmount(moved))
				lastReceived = received
			}
			// Wait for the outputs of uncertain submissions too: a later arrival resolves them.
			if len(missing) == 0 {
				break
			}
		}
		// Poll every interval; the final observation starts at a fixed point before the deadline (at once if a
		// poll before it ran into it), and polling goes on after it while the wait lasts.
		wake := r.now().Add(protectPollInterval)
		if early && wake.After(finalStart) {
			wake = finalStart
		}
		if last := deadline.Add(-protectLastPollBudget); !wake.Before(last) {
			if !r.now().Before(last) {
				break
			}
			wake = last
		}
		if wake.After(r.now()) {
			r.sleep(wake.Sub(r.now()))
		}
	}
	if final == nil {
		fmt.Fprintf(r.output, "Result:\n  Balances unavailable; the daemon acknowledged %s HTN broadcast to %s.\n", protectAmount(moved), target)
	} else {
		fmt.Fprintf(r.output, "Result:\n  Protected by ML-DSA-44: %s HTN\n  Not protected: %s HTN available, %s HTN pending\n",
			protectAmount(final.protected), protectAmount(final.available), protectAmount(final.pending))
		if (final.available > 0 || final.pending > 0) && received >= moved && !r.miningRewards {
			fmt.Fprintf(r.output, "HTN remains on Schnorr or ECDSA addresses. If payouts or payments still go there, point them at %s.\n", target)
		}
	}
	if received < moved && readErr != nil {
		fmt.Fprintln(r.output, "Could not read the target's coins to look for this run's outputs.")
	}
	if final != nil && moved > 0 {
		scope := "this run's outputs"
		if len(unknown) > 0 {
			scope = "the outputs of this run's acknowledged transactions"
		}
		fmt.Fprintf(r.output, "Listed on %s: %s of %s HTN in %s.\n", target, protectAmount(received), protectAmount(moved), scope)
	}
	if received < moved {
		// A listing shows unspent outputs only, so it cannot tell a pending transaction from a spent output.
		switch {
		case final == nil:
			fmt.Fprintf(r.output, "Not confirmed: outputs of %s.\n", strings.Join(unseen, ", "))
		case readErr != nil:
			fmt.Fprintf(r.output, "Not listed at the last successful poll: outputs of %s. They may still be on the way, or already spent.\n", strings.Join(unseen, ", "))
		default:
			fmt.Fprintf(r.output, "Not listed: outputs of %s. They may still be on the way, or already spent.\n", strings.Join(unseen, ", "))
		}
		duplicates := make(map[string]bool)
		for _, transaction := range acknowledged {
			duplicates[transaction.id] = transaction.duplicate
		}
		var held []string
		for _, id := range unseen {
			if duplicates[id] {
				held = append(held, id)
			}
		}
		if len(held) < len(unseen) {
			fmt.Fprintln(r.output, "While it keeps running, the wallet daemon re-submits lost transactions for up to 2 hours.")
		}
		if len(held) > 0 {
			fmt.Fprintf(r.output, "The node's duplicate reply for %s created no new rebroadcast record in the wallet daemon.\n", strings.Join(held, ", "))
		}
	}
	for _, transaction := range unknown {
		fmt.Fprintf(r.output, "Outcome unknown: %s HTN in transaction %s. The daemon's answer does not say whether it was submitted.\n",
			protectAmount(transaction.amount()), transaction.id)
		if coins != nil {
			if _, missing := protectArrived(coins, target, []protectTransaction{transaction}); len(missing) == 0 {
				fmt.Fprintln(r.output, "  Its outputs are listed on the target.")
			}
		}
	}
	if r.miningRewards {
		fmt.Fprintf(r.output, "Mining rewards were paid to an address listed above. If you still mine to it, set your payout address\nto %s so new rewards are protected (through htn-stratum-bridge, this needs v1.9.0 or newer).\n", target)
	}
	if stopped {
		fmt.Fprintln(r.output, protectReservationNotice)
	}
	// Only "nothing spendable" and "too small to pay the fee" are expected ends of the builders' work; any other
	// builder error fails the run even when no classical HTN is left to show for it.
	builderFailed := lastErr != nil && !errors.Is(lastErr, errProtectNoneLeft) && !errors.Is(lastErr, errProtectSmallCoins)
	if readErr != nil || final == nil || final.available > 0 || received < moved || stopped || builderFailed {
		// The balance counts coins the builders skip, such as those reserved for an unmined transaction, so the
		// remaining total and what the builders could select are reported apart, with no cause guessed.
		builderEnd := readErr == nil && final != nil && final.available > 0 && received >= moved && !stopped
		switch {
		case builderEnd && errors.Is(lastErr, errProtectNoneLeft):
			fmt.Fprintf(r.output, "%s HTN remains available on Schnorr or ECDSA addresses, but the wallet daemon could select no coins to spend from it.\n", protectAmount(final.available))
		case builderEnd && errors.Is(lastErr, errProtectSmallCoins):
			fmt.Fprintln(r.output, lastErr)
			return errors.Errorf("%s HTN remains available on Schnorr or ECDSA addresses; the coins the wallet daemon could select "+
				"cannot pay the fee and still leave an output above the dust limit (see above), so protect cannot move them now.", protectAmount(final.available))
		case lastErr != nil:
			fmt.Fprintln(r.output, lastErr)
		}
		if readErr != nil {
			if final != nil {
				fmt.Fprintln(r.output, "Balances above are from the last successful poll.")
			}
			fmt.Fprintln(r.output, readErr)
		}
		return errors.New("run htnwallet protect again later")
	}
	fmt.Fprintln(r.output, "All spendable HTN is now protected.")
	return nil
}
