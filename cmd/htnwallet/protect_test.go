package main

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/pb"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/keys"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet/serialization"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/consensushashing"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/txscript"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/utxo"
	"github.com/HoosatNetwork/HTND/v2/domain/dagconfig"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
	"github.com/HoosatNetwork/HTND/v2/util"
	"github.com/pkg/errors"
	"google.golang.org/grpc"
)

// This implements the client directly: no listener, files, or live node is needed.
type protectDaemon struct {
	pb.HtnwalletdClient
	t                                                     *testing.T
	initial, final                                        *pb.GetBalanceResponse
	coins                                                 *pb.GetUTXOsResponse
	nextBalances                                          []*pb.GetBalanceResponse
	unmined                                               bool  // no sent transaction is listed in the readout
	minedPerPoll                                          []int // how many sent transactions each readout listing shows
	extraUTXOs                                            []*pb.WalletUtxo
	lostReply                                             bool   // a broadcast error comes after the daemon submitted the transaction
	replyID                                               string // a successful broadcast names this ID instead of the transaction's
	out                                                   *bytes.Buffer
	target                                                string
	compoundErr, sendErr                                  error
	balanceHook                                           func(context.Context) error
	newErr, balanceErr                                    error
	compounds, sends                                      [][]byte
	broadcastErrors                                       []error
	balances, listings, newAddresses, creates, broadcasts int
	from                                                  [][]string
	limits                                                []string
	sent                                                  [][]byte
	shown                                                 []string // the daemon's receive addresses
}

func (d *protectDaemon) GetBalance(ctx context.Context, _ *pb.GetBalanceRequest, _ ...grpc.CallOption) (*pb.GetBalanceResponse, error) {
	d.balances++
	if d.balanceHook != nil {
		if err := d.balanceHook(ctx); err != nil {
			return nil, err
		}
	}
	if _, ok := ctx.Deadline(); !ok {
		d.t.Fatal("balance has no deadline")
	}
	if d.balanceErr != nil {
		return nil, d.balanceErr
	}
	if d.balances == 1 {
		return d.initial, nil
	}
	if len(d.nextBalances) > 0 {
		response := d.nextBalances[0]
		d.nextBalances = d.nextBalances[1:]
		return response, nil
	}
	return d.final, nil
}
func (d *protectDaemon) ShowAddresses(_ context.Context, request *pb.ShowAddressesRequest, _ ...grpc.CallOption) (*pb.ShowAddressesResponse, error) {
	if request.AddressType != pb.AddressType_ADDRESS_TYPE_P2PK || request.IncludeAll {
		d.t.Fatal("wrong address listing request")
	}
	return &pb.ShowAddressesResponse{Address: d.shown}, nil
}
func (d *protectDaemon) GetUTXOs(context.Context, *pb.GetUTXOsRequest, ...grpc.CallOption) (*pb.GetUTXOsResponse, error) {
	d.listings++
	if d.newAddresses == 0 {
		return d.coins, nil
	}
	// The readout: the sent transactions that are in a block, as the node lists their outputs on the target.
	mined := len(d.sent)
	if d.unmined {
		mined = 0
	}
	if len(d.minedPerPoll) > 0 {
		mined, d.minedPerPoll = d.minedPerPoll[0], d.minedPerPoll[1:]
	}
	response := &pb.GetUTXOsResponse{Utxos: append([]*pb.WalletUtxo(nil), d.extraUTXOs...)}
	for _, raw := range d.sent[:min(mined, len(d.sent))] {
		tx, err := libhtnwallet.ExtractTransaction(raw, false)
		if err != nil {
			d.t.Fatal(err)
		}
		for index, output := range tx.Outputs {
			response.Utxos = append(response.Utxos, &pb.WalletUtxo{Address: d.target, UtxoEntry: &pb.UtxoEntry{Amount: output.Value},
				Outpoint: &pb.Outpoint{TransactionId: consensushashing.TransactionID(tx).String(), Index: uint32(index)}})
		}
	}
	return response, nil
}

func protectTxID(t *testing.T, raw []byte) string {
	t.Helper()
	tx, err := libhtnwallet.ExtractTransaction(raw, false)
	if err != nil {
		t.Fatal(err)
	}
	return consensushashing.TransactionID(tx).String()
}
func (d *protectDaemon) NewAddress(_ context.Context, request *pb.NewAddressRequest, _ ...grpc.CallOption) (*pb.NewAddressResponse, error) {
	d.newAddresses++
	if request.AddressType != pb.AddressType_ADDRESS_TYPE_MLDSA44 {
		d.t.Fatal("wrong target address type")
	}
	return &pb.NewAddressResponse{Address: d.target}, d.newErr
}
func (d *protectDaemon) requireExactFrom(exact bool) {
	// Both builders must be asked for coins on the listed addresses only, not on other forms of the same keys.
	if !exact {
		d.t.Fatal("builder request without exactFromAddresses")
	}
}

func (d *protectDaemon) CreateUnsignedCompoundTransaction(_ context.Context, request *pb.CreateUnsignedCompoundTransactionRequest, _ ...grpc.CallOption) (*pb.CreateUnsignedCompoundTransactionResponse, error) {
	d.requireExactFrom(request.ExactFromAddresses)
	d.creates++
	d.from = append(d.from, append([]string(nil), request.From...))
	d.limits = append(d.limits, request.GetLimit())
	if !request.UseExistingChangeAddress || request.Address != d.target {
		d.t.Fatal("wrong compound request")
	}
	if len(d.compounds) == 0 {
		if d.compoundErr != nil {
			return nil, d.compoundErr
		}
		// As the daemon: one coin left for the send-all fallback, or none at all.
		if len(d.sends) == 0 {
			return nil, errors.New("no spendable UTXOs for compounding")
		}
		return nil, errors.New("need at least 2 UTXOs to compound")
	}
	tx := d.compounds[0]
	d.compounds = d.compounds[1:]
	return &pb.CreateUnsignedCompoundTransactionResponse{UnsignedTransactions: [][]byte{tx}}, nil
}
func (d *protectDaemon) CreateUnsignedTransactions(_ context.Context, request *pb.CreateUnsignedTransactionsRequest, _ ...grpc.CallOption) (*pb.CreateUnsignedTransactionsResponse, error) {
	d.requireExactFrom(request.ExactFromAddresses)
	d.creates++
	d.from = append(d.from, append([]string(nil), request.From...))
	d.limits = append(d.limits, request.GetLimit())
	if !request.IsSendAll || !request.UseExistingChangeAddress || request.Address != d.target {
		d.t.Fatal("wrong send-all request")
	}
	if len(d.sends) == 0 {
		if d.sendErr != nil {
			return nil, d.sendErr
		}
		return nil, errors.New("couldn't find funds to spend")
	}
	tx := d.sends[0]
	d.sends = d.sends[1:]
	return &pb.CreateUnsignedTransactionsResponse{UnsignedTransactions: [][]byte{tx}}, nil
}
func (d *protectDaemon) Broadcast(_ context.Context, request *pb.BroadcastRequest, _ ...grpc.CallOption) (*pb.BroadcastResponse, error) {
	d.broadcasts++
	if len(request.Transactions) != 1 {
		d.t.Fatal("broadcast must contain exactly one transaction")
	}
	if id := protectTxID(d.t, request.Transactions[0]); !strings.Contains(d.out.String(), "id "+id+"\n") {
		d.t.Fatalf("transaction %s submitted before its ID was printed", id)
	}
	tx, err := serialization.DeserializePartiallySignedTransaction(request.Transactions[0])
	if err != nil {
		d.t.Fatal(err)
	}
	for _, input := range tx.PartiallySignedInputs {
		if len(input.PubKeySignaturePairs[0].Signature) == 0 {
			d.t.Fatal("unsigned broadcast")
		}
	}
	id := protectTxID(d.t, request.Transactions[0])
	if len(d.broadcastErrors) > 0 {
		err := d.broadcastErrors[0]
		d.broadcastErrors = d.broadcastErrors[1:]
		if err != nil {
			if d.lostReply {
				d.sent = append(d.sent, request.Transactions[0])
			}
			// "{id}" stands for the submitted transaction's ID, as the node writes it into its replies.
			return nil, errors.New(strings.ReplaceAll(err.Error(), "{id}", id))
		}
	}
	d.sent = append(d.sent, request.Transactions[0])
	if d.replyID != "" {
		id = d.replyID
	}
	return &pb.BroadcastResponse{TxIDs: []string{id}}, nil
}

type protectFixture struct {
	r         *protectRun
	d         *protectDaemon
	out       *bytes.Buffer
	classical []string
	source    string // the address f.unsigned spends from by default
	target    util.Address
	sleeps    []time.Duration
}

func newProtectFixture(t *testing.T) *protectFixture {
	t.Helper()
	const mnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"
	params := &dagconfig.MainnetParams
	file, err := keys.NewFileFromMnemonic(params, mnemonic, "test-password")
	if err != nil {
		t.Fatal(err)
	}
	target, err := libhtnwallet.MLDSA44Address(params, file.MLDSA44.ExternalPublicKeyHashes[7])
	if err != nil {
		t.Fatal(err)
	}
	internal, err := libhtnwallet.MLDSA44ScriptHashAddress(params, file.MLDSA44.InternalPublicKeyHashes[1])
	if err != nil {
		t.Fatal(err)
	}
	f := &protectFixture{out: new(bytes.Buffer), target: target}
	initial := &pb.GetBalanceResponse{}
	coins := &pb.GetUTXOsResponse{}
	for _, kind := range []libhtnwallet.SingleSigAddressType{libhtnwallet.SingleSigAddressTypeP2PK, libhtnwallet.SingleSigAddressTypeP2PKH, libhtnwallet.SingleSigAddressTypeP2SH} {
		address, err := libhtnwallet.AddressWithSingleSigAddressType(params, file.ExtendedPublicKeys, 1, "m/0/1", false, kind)
		if err != nil {
			t.Fatal(err)
		}
		f.classical = append(f.classical, address.String())
		initial.AddressBalances = append(initial.AddressBalances, &pb.AddressBalances{Address: address.String(), Available: 200_000, Pending: 100})
		coins.Utxos = append(coins.Utxos, &pb.WalletUtxo{Address: address.String(), DerivationPath: "m/0/1", UtxoEntry: &pb.UtxoEntry{Amount: 200_100}})
	}
	native, err := libhtnwallet.MLDSA44Address(params, file.MLDSA44.ExternalPublicKeyHashes[2])
	if err != nil {
		t.Fatal(err)
	}
	initial.AddressBalances = append(initial.AddressBalances,
		&pb.AddressBalances{Address: native.String(), Pending: 300_000},
		&pb.AddressBalances{Address: internal.String(), Available: 400_000})
	first, err := libhtnwallet.AddressWithSingleSigAddressType(params, file.ExtendedPublicKeys, 1, "m/0/1", false, libhtnwallet.SingleSigAddressTypeP2PK)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(f.classical)
	source, err := libhtnwallet.Address(params, file.ExtendedPublicKeys, 1, "m/0/1", false)
	if err != nil {
		t.Fatal(err)
	}
	f.source = source.String()
	f.d = &protectDaemon{t: t, out: f.out, shown: []string{first.String(), "second address"}, initial: initial, final: &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: target.String(), Pending: 1_000_000}}}, coins: coins, target: target.String()}
	now := time.Now()
	f.r = &protectRun{conf: &protectConfig{Password: "test-password", Yes: true, Limit: "123", NetworkFlags: config.NetworkFlags{ActiveNetParams: params}}, keysFile: file,
		input: strings.NewReader(""), output: f.out, readoutTimeout: 3 * time.Minute,
		now: func() time.Time { return now }, sleep: func(delay time.Duration) { f.sleeps = append(f.sleeps, delay); now = now.Add(delay) },
		daemon: f.d}
	return f
}

func (f *protectFixture) unsigned(t *testing.T, id byte, source util.Address, redeem []byte, target util.Address) []byte {
	t.Helper()
	return f.unsignedPaying(t, id, source, redeem, target, 190_000)
}

func (f *protectFixture) unsignedPaying(t *testing.T, id byte, source util.Address, redeem []byte, target util.Address, amount uint64) []byte {
	t.Helper()
	if source == nil {
		var err error
		source, err = libhtnwallet.Address(f.r.conf.NetParams(), f.r.keysFile.ExtendedPublicKeys, 1, "m/0/1", false)
		if err != nil {
			t.Fatal(err)
		}
	}
	if target == nil {
		target = f.target
	}
	script, err := txscript.PayToAddrScript(source)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := libhtnwallet.CreateUnsignedTransaction(f.r.keysFile.ExtendedPublicKeys, 1,
		[]*libhtnwallet.Payment{{Address: target, Amount: amount}}, []*libhtnwallet.UTXO{{
			Outpoint:  &externalapi.DomainOutpoint{TransactionID: *externalapi.NewDomainTransactionIDFromByteArray(&[externalapi.DomainHashSize]byte{id})},
			UTXOEntry: utxo.NewUTXOEntry(200_000, script, false, 1), DerivationPath: "m/0/1", RedeemScript: redeem,
		}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

// TestProtectRefusalsBeforeConnect runs the command's entry point against an address where no daemon listens: the
// keys-file refusal must come first, so removing the pre-connect check turns it into a connection error.
func TestProtectRefusalsBeforeConnect(t *testing.T) {
	f := newProtectFixture(t)
	other, err := keys.NewFileFromMnemonic(f.r.conf.NetParams(), "legal winner thank year wave sausage worth useful legal winner thank yellow", "test-password")
	if err != nil {
		t.Fatal(err)
	}
	original := *f.r.keysFile
	for _, name := range []string{"multisig", "imported", "watch-only", "empty pool"} {
		t.Run(name, func(t *testing.T) {
			file := original
			want := ""
			switch name {
			case "multisig":
				file.ExtendedPublicKeys = append(append([]string(nil), file.ExtendedPublicKeys...), other.ExtendedPublicKeys...)
				want = "protect does not handle multisig wallets:"
			case "imported":
				imported, err := keys.NewImportedFile(f.r.conf.NetParams(), libhtnwallet.ImportedKeyTypePrivateKey, strings.Repeat("0", 63)+"1", nil, "test-password")
				if err != nil {
					t.Fatal(err)
				}
				file = *imported
				want = "This wallet was imported from a private key or a web wallet and holds no ML-DSA-44 keys. Create a new wallet in a new file with htnwallet create --keys-file <new-file>"
			case "watch-only":
				file.EncryptedMnemonics = nil
				want = "This keys file holds no mnemonic"
			case "empty pool":
				file.MLDSA44 = nil
				want = "This wallet has no ML-DSA-44 keys yet"
			}
			path := filepath.Join(t.TempDir(), "keys.json")
			if err := file.SetPath(f.r.conf.NetParams(), path, true); err != nil {
				t.Fatal(err)
			}
			if err := file.Save(); err != nil {
				t.Fatal(err)
			}
			conf := *f.r.conf
			conf.KeysFile, conf.DaemonAddress = path, "127.0.0.1:1"
			err := protect(&conf)
			if err == nil || !strings.HasPrefix(err.Error(), want) || !strings.HasSuffix(err.Error(), "Nothing was moved.") ||
				(name == "imported" && !strings.Contains(err.Error(), "send your coins to that address from this wallet")) {
				t.Fatalf("wrong refusal: %v", err)
			}
		})
	}
}

func TestProtectPlanAndClassification(t *testing.T) {
	f := newProtectFixture(t)
	f.r.conf.Yes = false
	f.d.coins.Utxos = f.d.coins.Utxos[:1]
	if err := f.r.run(); err != nil {
		t.Fatal(err)
	}
	plan, err := f.r.classify(f.d.initial)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plan.from, f.classical) || plan.available != 600_000 || plan.pending != 300 || plan.protected != 700_000 {
		t.Fatalf("wrong classification: %+v", plan)
	}
	if !strings.Contains(f.out.String(), "The node listed only part of these coins (1 of them)") ||
		!strings.Contains(f.out.String(), "Plan: move the 0.00600000 HTN available now on these addresses") ||
		!strings.Contains(f.out.String(), "Confirming covers these addresses, not only this amount: coins on them that become spendable, and\npayments that arrive on them, during the run can move too") {
		t.Fatal(f.out.String())
	}
}

func TestProtectDeclined(t *testing.T) {
	for _, input := range []string{"n\n", "", "yes\n", "Y\n", "y"} {
		t.Run(fmt.Sprintf("input_%q", input), func(t *testing.T) {
			f := newProtectFixture(t)
			f.r.conf.Yes = false
			f.r.conf.Password = "wrong"
			f.r.input = strings.NewReader(input)
			if err := f.r.run(); err != nil {
				t.Fatal(err)
			}
			if f.d.newAddresses != 0 || f.d.creates != 0 || f.d.broadcasts != 0 {
				t.Fatal("decline mutated the wallet")
			}
		})
	}
}

func TestProtectNothingToMove(t *testing.T) {
	for _, pending := range []uint64{0, 100} {
		f := newProtectFixture(t)
		f.d.initial = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: f.classical[0], Pending: pending}}}
		if err := f.r.run(); err != nil {
			t.Fatal(err)
		}
		want := "Nothing to protect:"
		if pending > 0 {
			want = "Nothing to move now:"
		}
		if !strings.Contains(f.out.String(), want) || f.d.newAddresses != 0 || f.d.creates != 0 || f.d.broadcasts != 0 {
			t.Fatal(f.out.String())
		}
	}
}

func TestProtectOwnershipRefusesBeforeCreate(t *testing.T) {
	for _, kind := range []string{"outside pool", "tampered pool", "classical target"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			hash := bytes.Repeat([]byte{0x42}, 32)
			address, err := libhtnwallet.MLDSA44Address(f.r.conf.NetParams(), hash)
			if err != nil {
				t.Fatal(err)
			}
			f.d.target = address.String()
			if kind == "tampered pool" {
				f.r.keysFile.MLDSA44.ExternalPublicKeyHashes[7] = hash
			}
			if kind == "classical target" {
				f.d.target = f.classical[0]
			}
			err = f.r.run()
			if err == nil || !strings.Contains(err.Error(), "Ownership check failed") {
				t.Fatalf("wanted ownership refusal, got %v", err)
			}
			if f.d.newAddresses != 1 || f.d.creates != 0 || f.d.broadcasts != 0 {
				t.Fatal("ownership failure built a transaction")
			}
		})
	}
}

func TestProtectPasswordActivationAndSyncRefusals(t *testing.T) {
	for _, kind := range []string{"password", "activation", "sync"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			want := "message authentication failed"
			newCalls := 0
			switch kind {
			case "password":
				f.r.conf.Password = "wrong"
			case "activation":
				want = "ML-DSA-44 is not active on hoosat-mainnet yet"
				f.d.newErr = errors.New(want)
				newCalls = 1
			case "sync":
				want = "wallet daemon is not synced yet"
				f.d.balanceErr = errors.New(want)
			}
			err := f.r.run()
			if err == nil || !strings.Contains(err.Error(), want) || !strings.HasSuffix(err.Error(), "Nothing was moved.") {
				t.Fatalf("wrong refusal: %v", err)
			}
			if f.d.newAddresses != newCalls || f.d.creates != 0 || f.d.broadcasts != 0 {
				t.Fatal("refusal moved funds or consumed an index")
			}
		})
	}
}

func TestProtectCompoundThenSendAll(t *testing.T) {
	f := newProtectFixture(t)
	f.r.conf.Yes = false
	f.r.input = strings.NewReader("y\n")
	f.d.compounds = [][]byte{f.unsigned(t, 1, nil, nil, nil), f.unsigned(t, 2, nil, nil, nil)}
	f.d.sends = [][]byte{f.unsigned(t, 3, nil, nil, nil)}
	if err := f.r.run(); err != nil {
		t.Fatal(err)
	}
	if f.d.creates != 4 || f.d.broadcasts != 3 {
		t.Fatalf("creates %d broadcasts %d", f.d.creates, f.d.broadcasts)
	}
	for i, from := range f.d.from {
		if !reflect.DeepEqual(from, f.classical) || f.d.limits[i] != "123" {
			t.Fatalf("unsafe source or wrong limit: %v, %s", from, f.d.limits[i])
		}
	}
	for _, text := range []string{"receive index 7", "Ownership check passed", "Transaction 3:", "id " + protectTxID(t, f.d.sent[0]), "fee 0.00010000 HTN", "All spendable HTN is now protected.",
		"Waiting up to 3 minutes for this run's outputs to be listed on the target", "HTN in this run's outputs."} {
		if !strings.Contains(f.out.String(), text) {
			t.Fatalf("missing %q: %s", text, f.out.String())
		}
	}
}

func TestProtectBroadcastErrors(t *testing.T) {
	for _, kind := range []string{"rate limit", "ambiguous", "stale inputs"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.compounds = [][]byte{f.unsigned(t, 1, nil, nil, nil), f.unsigned(t, 2, nil, nil, nil), f.unsigned(t, 3, nil, nil, nil)}
			message := "broadcast timed out"
			if kind == "rate limit" {
				message = "Compound transaction rate limit exceeded"
			}
			if kind == "stale inputs" {
				message = "already spent by transaction"
			}
			f.d.broadcastErrors = []error{nil, errors.New(message)}
			err := f.r.run()
			if kind == "rate limit" {
				if err != nil || len(f.sleeps) != 1 || f.sleeps[0] != 30*time.Second || f.d.broadcasts != 3 {
					t.Fatalf("retry failed: %v, sleeps %v, broadcasts %d", err, f.sleeps, f.d.broadcasts)
				}
			} else {
				// An unknown outcome is waited for in the readout; a refusal has nothing to wait for.
				if err == nil || f.d.creates != 2 || f.d.broadcasts != 2 || (kind == "stale inputs" && len(f.sleeps) != 0) {
					t.Fatalf("rebuilt after failure: %v, creates %d", err, f.d.creates)
				}
				if !strings.Contains(f.out.String(), message) || !strings.Contains(f.out.String(), "id "+protectTxID(t, f.d.sent[0])) || !strings.Contains(f.out.String(), "Result:") {
					t.Fatal(f.out.String())
				}
			}
		})
	}
}

func TestProtectNeverSignsMLDSA44Inputs(t *testing.T) {
	for _, p2sh := range []bool{false, true} {
		t.Run(fmt.Sprintf("P2SH_%t", p2sh), func(t *testing.T) {
			f := newProtectFixture(t)
			hash := f.r.keysFile.MLDSA44.ExternalPublicKeyHashes[1]
			source, err := libhtnwallet.MLDSA44Address(f.r.conf.NetParams(), hash)
			if err != nil {
				t.Fatal(err)
			}
			var redeem []byte
			if p2sh {
				source, err = libhtnwallet.MLDSA44ScriptHashAddress(f.r.conf.NetParams(), hash)
				if err != nil {
					t.Fatal(err)
				}
				redeem, err = libhtnwallet.MLDSA44SingleSigRedeemScript(hash)
				if err != nil {
					t.Fatal(err)
				}
			}
			f.d.compounds = [][]byte{f.unsigned(t, 1, source, redeem, nil)}
			f.r.daemon = f.d
			signs := 0
			_, err, stopped := f.r.move(f.classical, f.d.target, func([]byte) ([]byte, error) { signs++; return nil, errors.New("unexpected signing") })
			if err == nil || !strings.Contains(err.Error(), "ML-DSA-44 input") || !stopped || signs != 0 || f.d.broadcasts != 0 || f.d.creates != 1 {
				t.Fatalf("protected input reached signing: %v, signs %d, broadcasts %d", err, signs, f.d.broadcasts)
			}
		})
	}
}

func TestProtectRefusesWrongOutputAndSigningFailure(t *testing.T) {
	for _, kind := range []string{"output", "signing"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.r.daemon = f.d
			target, err := util.DecodeAddress(f.classical[0], f.r.conf.NetParams().Prefix)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "signing" {
				target = f.target
			}
			f.d.compounds = [][]byte{f.unsigned(t, 1, nil, nil, target)}
			signs := 0
			_, err, stopped := f.r.move(f.classical, f.d.target, func([]byte) ([]byte, error) { signs++; return nil, errors.New("signing test failure") })
			if err == nil || !stopped || f.d.broadcasts != 0 || f.d.creates != 1 {
				t.Fatal("unsafe retry after validation/signing failure")
			}
			if kind == "output" && signs != 0 {
				t.Fatal("signed a wrong output")
			}
		})
	}
}

func TestProtectReadoutRemainingAndTimeout(t *testing.T) {
	for _, kind := range []string{"remaining", "timeout", "pending only"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.sends = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
			switch kind {
			case "remaining":
				f.d.final.AddressBalances = append(f.d.final.AddressBalances, &pb.AddressBalances{Address: f.classical[0], Available: 1})
			case "timeout":
				f.d.final = &pb.GetBalanceResponse{}
				f.d.unmined = true
			case "pending only":
				f.d.final.AddressBalances = append(f.d.final.AddressBalances, &pb.AddressBalances{Address: f.classical[0], Pending: 1})
			}
			err := f.r.run()
			if (err == nil) != (kind == "pending only") {
				t.Fatalf("unexpected result %v", err)
			}
			hint := fmt.Sprintf("HTN remains on Schnorr or ECDSA addresses. If payouts or payments still go there, point them at %s.", f.d.target)
			if strings.Contains(f.out.String(), hint) != (kind != "timeout") || strings.Contains(f.out.String(), "New HTN still arrives") {
				t.Fatal(f.out.String())
			}
			for i, delay := range f.sleeps {
				// The last poll comes 5 s before the end of the wait.
				if delay != 10*time.Second && (i != len(f.sleeps)-1 || delay != 5*time.Second) {
					t.Fatalf("readout poll interval: %v", delay)
				}
			}
			// Polls every 10 s up to 170 s of the 3-minute wait, and a last one at 175 s.
			if kind == "timeout" && (!strings.Contains(f.out.String(), "Not listed: outputs of "+protectTxID(t, f.d.sent[0])) || len(f.sleeps) != 18) {
				t.Fatalf("timeout not reported: sleeps %d, %s", len(f.sleeps), f.out.String())
			}
		})
	}
}

func TestProtectReadoutWaitsForAllMovedValue(t *testing.T) {
	f := newProtectFixture(t)
	f.d.compounds = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
	f.d.sends = [][]byte{f.unsigned(t, 2, nil, nil, nil)}
	f.d.minedPerPoll = []int{0, 1, 2}
	if err := f.r.run(); err != nil {
		t.Fatal(err)
	}
	if len(f.sleeps) != 2 || f.d.balances != 4 {
		t.Fatalf("readout stopped before all value arrived: %d sleeps, %d balance calls", len(f.sleeps), f.d.balances)
	}
	if !strings.Contains(f.out.String(), "0.00380000 of 0.00380000 HTN in this run's outputs.") || !strings.Contains(f.out.String(), "0.00190000 of 0.00380000 HTN listed") {
		t.Fatal(f.out.String())
	}
}

// TestProtectReadoutReportsObservationsOnly pins that the readout states what the two snapshots show: the
// listed outputs of this run beside the balance totals, never as part of them, and no cause for what remains.
func TestProtectReadoutReportsObservationsOnly(t *testing.T) {
	for _, kind := range []string{"listing ahead of balances", "outputs not listed, funds left"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.sends = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
			listed := "0.00190000 of 0.00190000 HTN in this run's outputs."
			if kind == "listing ahead of balances" {
				f.d.final = &pb.GetBalanceResponse{}
			} else {
				f.d.unmined = true
				f.d.final = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: f.source, Available: 200_000}}}
				listed = "0.00000000 of 0.00190000 HTN in this run's outputs."
			}
			f.r.run()
			out := f.out.String()
			for _, claim := range []string{"new on", "in a block", "these include"} {
				if strings.Contains(out, claim) {
					t.Fatalf("readout claims %q: %s", claim, out)
				}
			}
			if !strings.Contains(out, "Protected by ML-DSA-44: 0.00000000 HTN\n") || !strings.Contains(out, listed) {
				t.Fatal(out)
			}
		})
	}
}

// TestProtectReadoutMatchesThisRunsOutputs pins that only this run's outpoints on the target confirm it: an unrelated
// payment of the same value does not, and spending an older coin on the target does not hide an arrival.
func TestProtectReadoutMatchesThisRunsOutputs(t *testing.T) {
	for _, kind := range []string{"unrelated equal deposit", "older coin spent"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.sends = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
			// The target held 100_000 when the run started (the first balance answers before NewAddress).
			older := &pb.AddressBalances{Address: f.d.target, Available: 100_000}
			f.d.nextBalances = []*pb.GetBalanceResponse{{AddressBalances: []*pb.AddressBalances{older}}}
			arrived := kind == "older coin spent"
			if arrived {
				// The older coin was spent while this run's 190_000 arrived: the target's balance rose by only 90_000.
				f.d.final = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: f.d.target, Available: 190_000}}}
			} else {
				f.d.unmined = true
				f.d.extraUTXOs = []*pb.WalletUtxo{{Address: f.d.target, Outpoint: &pb.Outpoint{TransactionId: strings.Repeat("ab", 32)}, UtxoEntry: &pb.UtxoEntry{Amount: 190_000}}}
				f.d.final = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: f.d.target, Available: 290_000}, {Address: f.classical[0], Available: 200_100}}}
			}
			err := f.r.run()
			out := f.out.String()
			inBlock := strings.Contains(out, "0.00190000 of 0.00190000 HTN in this run's outputs.")
			unseen := strings.Contains(out, "Not listed: outputs of "+protectTxID(t, f.d.sent[0]))
			if inBlock != arrived || unseen == arrived || (err == nil) != arrived {
				t.Fatalf("arrived %v, result %v: %s", arrived, err, out)
			}
		})
	}
}

// TestProtectMiningRewardsHint pins the payout hint: it appears only when coinbase coins sit on an address
// this run moves from, since those rewards keep arriving at the old, unprotected address. A coinbase coin on a
// protected address is no reason for it.
func TestProtectMiningRewardsHint(t *testing.T) {
	for _, kind := range []string{"none", "on a source", "protected only"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.sends = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
			switch kind {
			case "on a source":
				f.d.coins.Utxos[0].UtxoEntry.IsCoinbase = true
			case "protected only":
				native := f.d.initial.AddressBalances[3].Address
				f.d.coins.Utxos = append(f.d.coins.Utxos, &pb.WalletUtxo{Address: native, UtxoEntry: &pb.UtxoEntry{Amount: 300_000, IsCoinbase: true}})
			}
			f.d.final.AddressBalances = append(f.d.final.AddressBalances, &pb.AddressBalances{Address: f.classical[1], Pending: 100})
			if err := f.r.run(); err != nil {
				t.Fatal(err)
			}
			hint := "Mining rewards were paid to an address listed above. If you still mine to it, set your payout address\nto " + f.d.target +
				" so new rewards are protected (through htn-stratum-bridge, this needs v1.9.0 or newer)."
			coinbase := kind == "on a source"
			// The mining hint names the same address as the general "HTN remains" line, so only one is printed.
			if strings.Contains(f.out.String(), hint) != coinbase || strings.Contains(f.out.String(), "HTN remains on") == coinbase {
				t.Fatalf("%s: %s", kind, f.out.String())
			}
		})
	}
}

func TestProtectRateLimitBoundAndReset(t *testing.T) {
	for _, kind := range []string{"compound", "send-all", "reset after success", "empty final balance"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.final = f.d.initial
			if kind == "empty final balance" {
				f.d.final = &pb.GetBalanceResponse{}
			}
			attempts, sleeps := 10, 9
			if kind == "reset after success" {
				attempts, sleeps = 20, 18
				f.d.final.AddressBalances = append(f.d.final.AddressBalances, &pb.AddressBalances{Address: f.d.target, Pending: 190_000})
			}
			for i := 0; i < attempts+1; i++ {
				tx := f.unsigned(t, byte(i+1), nil, nil, nil)
				if kind == "send-all" {
					f.d.sends = append(f.d.sends, tx)
				} else {
					f.d.compounds = append(f.d.compounds, tx)
				}
				var err error = errors.New("Compound transaction rate limit exceeded")
				if kind == "reset after success" && i == 9 {
					err = nil
				}
				f.d.broadcastErrors = append(f.d.broadcastErrors, err)
			}
			if err := f.r.run(); err == nil {
				t.Fatal("rate-limit exhaustion must exit with an error")
			}
			creates := attempts
			if kind == "send-all" {
				creates *= 2
			}
			if f.d.broadcasts != attempts || f.d.creates != creates || f.d.balances != 2 || len(f.sleeps) != sleeps {
				t.Fatalf("wrong bound or reset: broadcasts %d, creates %d, balances %d, sleeps %v", f.d.broadcasts, f.d.creates, f.d.balances, f.sleeps)
			}
			for _, delay := range f.sleeps {
				if delay != 30*time.Second {
					t.Fatalf("wrong backoff: %v", delay)
				}
			}
			output := f.out.String()
			if !strings.Contains(output, "Result:") || !strings.Contains(output, "10 consecutive rate-limit refusals") || strings.Contains(output, protectReservationNotice) {
				t.Fatal(output)
			}
		})
	}
}

func TestProtectCompoundAndSendAllErrors(t *testing.T) {
	// "empty final balance": a competing spend cleared the classical coins, so only the errors show the failure.
	for _, kind := range []string{"remaining coins", "empty final balance"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.compounds = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
			f.d.compoundErr = errors.New("failed to get DAG info")
			f.d.sendErr = errors.New("transaction exceeds standard mass; consolidate the wallet's coins first")
			f.d.final = f.d.initial
			if kind == "empty final balance" {
				f.d.sendErr = errors.New("failed to get DAG info")
				f.d.final = &pb.GetBalanceResponse{}
			}
			f.d.final.AddressBalances = append(f.d.final.AddressBalances, &pb.AddressBalances{Address: f.d.target, Pending: 190_000})
			if err := f.r.run(); err == nil {
				t.Fatal("a builder failure must exit with an error")
			}
			want := "compound: " + f.d.compoundErr.Error() + "; send-all: " + f.d.sendErr.Error()
			if !strings.Contains(f.out.String(), want) || !strings.Contains(f.out.String(), "Result:") || f.d.creates != 3 || f.d.broadcasts != 1 ||
				strings.Contains(f.out.String(), "All spendable HTN is now protected.") {
				t.Fatal(f.out.String())
			}
		})
	}
}

func TestProtectReadoutSlowAndFailedPolls(t *testing.T) {
	for _, kind := range []string{"slow first", "slow short", "first timeout", "later timeout", "classification failure"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.sends = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
			now := time.Now()
			f.r.now = func() time.Time { return now }
			f.r.sleep = func(delay time.Duration) {
				if delay != 10*time.Second {
					t.Fatalf("wrong poll interval: %v", delay)
				}
				now = now.Add(delay)
			}
			var previous context.Context
			start := now
			f.d.balanceHook = func(ctx context.Context) error {
				deadline, ok := ctx.Deadline()
				if f.d.balances > 1 && (!ok || time.Until(deadline) > start.Add(f.r.readoutTimeout).Sub(now)+time.Second) {
					t.Fatal("poll timeout reaches past the readout's wait")
				}
				if previous != nil && previous.Err() != context.Canceled {
					t.Fatal("previous poll context was not canceled")
				}
				previous = ctx
				if f.d.balances == 1 {
					return nil
				}
				if kind == "later timeout" && f.d.balances == 2 {
					return nil
				}
				// Simulate a poll crossing the readout deadline without a real sleep.
				now = now.Add(4 * time.Minute)
				if kind == "first timeout" || kind == "later timeout" {
					return context.DeadlineExceeded
				}
				return nil
			}
			if kind == "later timeout" || kind == "slow short" {
				f.d.nextBalances = []*pb.GetBalanceResponse{{}}
				f.d.minedPerPoll = []int{0}
			}
			if kind == "classification failure" {
				f.d.final = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: "invalid"}}}
			}
			err := f.r.run()
			if (err == nil) != (kind == "slow first") || !strings.Contains(f.out.String(), "Result:") {
				t.Fatalf("result %v: %s", err, f.out.String())
			}
			wantCalls := 2
			if kind == "later timeout" {
				wantCalls = 3
				if !strings.Contains(f.out.String(), "Not listed at the last successful poll: outputs of "+protectTxID(t, f.d.sent[0])) {
					t.Fatal(f.out.String())
				}
			}
			if f.d.balances != wantCalls {
				t.Fatalf("polled after deadline: %d calls", f.d.balances)
			}
			if kind == "first timeout" || kind == "classification failure" {
				if !strings.Contains(f.out.String(), "Balances unavailable; the daemon acknowledged 0.00190000 HTN broadcast to "+f.d.target) ||
					!strings.Contains(f.out.String(), "Could not read the target's coins to look for this run's outputs.") ||
					strings.Contains(f.out.String(), "Not listed:") || !strings.Contains(f.out.String(), "Not confirmed: outputs of "+protectTxID(t, f.d.sent[0])) {
					t.Fatal(f.out.String())
				}
			}
		})
	}
}

func TestProtectSmallCoinsReadout(t *testing.T) {
	for _, kind := range []string{"single coin", "multiple coins", "dust output", "after progress", "compound failure", "send-all failure", "unseen target", "readout failure"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.initial = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: f.source, Available: 100}}}
			f.d.final = f.d.initial
			f.d.compoundErr = errors.New("need at least 2 UTXOs to compound")
			f.d.sendErr = errors.New("Insufficient funds for send all: 0.000001 available, while the fee is 0.000100")
			wantSmall := true
			switch kind {
			case "multiple coins":
				f.d.compoundErr = errors.New("not enough funds: total 100 sompi < fee 20000 sompi")
			case "dust output":
				f.d.compoundErr = errors.New("no funded, standard-mass compound of at least 2 inputs with a non-dust output could be built from the selected coins")
				f.d.sendErr = errors.New("send all would pay 1 sompi after the fee of 10000 sompi, which is below the relay dust threshold")
			case "after progress", "unseen target":
				f.d.compounds = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
				if kind == "after progress" {
					f.d.final.AddressBalances = append(f.d.final.AddressBalances, &pb.AddressBalances{Address: f.d.target, Pending: 190_000})
				} else {
					f.d.unmined = true
					wantSmall = false
				}
			case "compound failure":
				f.d.compoundErr = errors.New("wallet daemon is not synced yet")
				wantSmall = false
			case "send-all failure":
				f.d.sendErr = errors.New("failed to get DAG info")
				wantSmall = false
			case "readout failure":
				f.d.balanceHook = func(context.Context) error {
					if f.d.balances > 1 {
						return context.DeadlineExceeded
					}
					return nil
				}
				wantSmall = false
			}
			err := f.r.run()
			if err == nil || !strings.Contains(f.out.String(), "Result:") {
				t.Fatalf("result %v: %s", err, f.out.String())
			}
			want := "0.00000100 HTN remains available on Schnorr or ECDSA addresses; the coins the wallet daemon could select cannot pay the fee and still leave an output above the dust limit (see above), so protect cannot move them now."
			if wantSmall {
				if err.Error() != want || strings.Contains(strings.ToLower(f.out.String()), "run htnwallet protect again") || strings.Contains(f.out.String(), protectReservationNotice) {
					t.Fatalf("misleading dust advice: %v, %s", err, f.out.String())
				}
			} else if err.Error() != "run htnwallet protect again later" {
				t.Fatalf("other failure misreported as small coins: %v", err)
			}
		})
	}
}

func TestProtectMaturedDuringRunReadout(t *testing.T) {
	for _, kind := range []string{"matured", "all moved"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.initial = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: f.source, Available: 200_000}}}
			f.d.compounds = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
			f.d.compoundErr = errors.New("no spendable UTXOs for compounding")
			f.d.sendErr = errors.New("couldn't find funds to spend")
			f.d.final = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: f.d.target, Pending: 190_000}}}
			if kind == "matured" {
				f.d.final.AddressBalances = append(f.d.final.AddressBalances, &pb.AddressBalances{Address: f.classical[0], Available: 100})
			}
			err := f.r.run()
			out := f.out.String()
			if strings.Contains(out, "no spendable UTXOs") || strings.Contains(out, "couldn't find funds") {
				t.Fatalf("raw end-of-run error printed: %s", out)
			}
			if kind == "all moved" {
				if err != nil || !strings.Contains(out, "All spendable HTN is now protected.") {
					t.Fatalf("result %v: %s", err, out)
				}
				return
			}
			if err == nil || err.Error() != "run htnwallet protect again later" || !strings.Contains(out, "0.00000100 HTN remains available on Schnorr or ECDSA addresses, but the wallet daemon could select no coins to spend from it.") {
				t.Fatalf("result %v: %s", err, out)
			}
		})
	}
}

// TestProtectLimitCheckedAtParse pins that a bad --limit stops the command before it reads the keys file or
// contacts the daemon, so it can never take a receive address; the default and explicit 0 still pass. Explicit 0
// asks the node for its configured default limit, which is no node maximum, and the texts say so.
func TestProtectLimitCheckedAtParse(t *testing.T) {
	if field, _ := reflect.TypeOf(protectConfig{}).FieldByName("Limit"); !strings.Contains(field.Tag.Get("description"), "(0 uses the node's default limit)") {
		t.Fatalf("--limit description: %s", field.Tag.Get("description"))
	}
	for limit, valid := range map[string]bool{"": true, "0": true, "10000000": true, "abc": false, "-1": false, "10000001": false, "4294967296": false} {
		t.Run(fmt.Sprintf("limit_%q", limit), func(t *testing.T) {
			keysFile := filepath.Join(t.TempDir(), "missing.json")
			_, stderr, err := runWalletCLI(t, "", protectSubCmd, "--keys-file", keysFile, "--daemonaddress", "127.0.0.1:1", "--yes", "--limit="+limit)
			if err == nil {
				t.Fatal("protect with a missing keys file succeeded")
			}
			rejected := strings.Contains(stderr, "invalid --limit")
			if rejected == valid || strings.Contains(stderr, "missing.json") == !valid ||
				(rejected && !strings.Contains(stderr, "from 0 (the node's default limit) to 10000000")) {
				t.Fatalf("limit %q: %s", limit, stderr)
			}
		})
	}
}

// TestProtectVerifiesDaemonWallet pins that the plan and "nothing to protect" are attributed to the keys file only
// when the daemon's first receive address is that keys file's: a daemon on another wallet B, empty, holding only
// protected HTN or funded, must not be reported as the selected wallet A.
func TestProtectVerifiesDaemonWallet(t *testing.T) {
	params := &dagconfig.MainnetParams
	other, err := keys.NewFileFromMnemonic(params, "legal winner thank year wave sausage worth useful legal winner thank yellow", "test-password")
	if err != nil {
		t.Fatal(err)
	}
	otherFirst, err := libhtnwallet.AddressWithSingleSigAddressType(params, other.ExtendedPublicKeys, 1, "m/0/1", false, libhtnwallet.SingleSigAddressTypeP2PK)
	if err != nil {
		t.Fatal(err)
	}
	otherProtected, err := libhtnwallet.MLDSA44Address(params, other.MLDSA44.ExternalPublicKeyHashes[1])
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"other wallet empty", "other wallet protected only", "other wallet funded", "no receive address", "other network",
		"same mnemonic in ECDSA mode", "same mnemonic in ECDSA mode, listing protected only"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.r.conf.Yes = false
			f.r.conf.DaemonAddress = "localhost:8082"
			f.d.shown = []string{otherFirst.String()}
			switch kind {
			case "other wallet empty":
				f.d.coins = &pb.GetUTXOsResponse{}
				f.d.initial = &pb.GetBalanceResponse{}
			case "other wallet protected only":
				f.d.coins = &pb.GetUTXOsResponse{Utxos: []*pb.WalletUtxo{{Address: otherProtected.String(), DerivationPath: "m/0/1", UtxoEntry: &pb.UtxoEntry{Amount: 500_000}}}}
				f.d.initial = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: otherProtected.String(), Available: 500_000}}}
			case "other wallet funded":
				f.d.coins = &pb.GetUTXOsResponse{Utxos: []*pb.WalletUtxo{{Address: otherFirst.String(), DerivationPath: "m/0/1", UtxoEntry: &pb.UtxoEntry{Amount: 500_000}}}}
			case "no receive address":
				f.d.coins = &pb.GetUTXOsResponse{}
				f.d.shown = nil
				f.d.initial = &pb.GetBalanceResponse{}
			case "other network":
				// The daemon runs on mainnet; protect was started for testnet with the same keys.
				f.r.conf.NetworkFlags.ActiveNetParams = &dagconfig.TestnetParams
			case "same mnemonic in ECDSA mode", "same mnemonic in ECDSA mode, listing protected only":
				// The daemon's wallet is this mnemonic restored with --ecdsa: the same ML-DSA-44 addresses, other
				// secp256k1 ones. Its first listed coin is on an ML-DSA-44 address.
				params := f.r.conf.NetParams()
				ecdsaFirst, err := libhtnwallet.AddressWithSingleSigAddressType(params, f.r.keysFile.ExtendedPublicKeys, 1, "m/0/1", true, libhtnwallet.SingleSigAddressTypeP2PK)
				if err != nil {
					t.Fatal(err)
				}
				protected, err := libhtnwallet.MLDSA44Address(params, f.r.keysFile.MLDSA44.ExternalPublicKeyHashes[2])
				if err != nil {
					t.Fatal(err)
				}
				f.d.shown = []string{ecdsaFirst.String()}
				f.d.coins = &pb.GetUTXOsResponse{Utxos: []*pb.WalletUtxo{{Address: protected.String(), DerivationPath: "m/0/2", UtxoEntry: &pb.UtxoEntry{Amount: 300_000}}}}
				if kind == "same mnemonic in ECDSA mode" {
					f.d.coins.Utxos = append(f.d.coins.Utxos, &pb.WalletUtxo{Address: ecdsaFirst.String(), DerivationPath: "m/0/1", UtxoEntry: &pb.UtxoEntry{Amount: 500_000}})
				}
				f.d.initial = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: protected.String(), Available: 300_000},
					{Address: ecdsaFirst.String(), Available: 500_000}}}
			}
			err := f.r.run()
			if err == nil || !strings.HasPrefix(err.Error(), "Could not verify the selected wallet: the wallet daemon at localhost:8082") ||
				!strings.HasSuffix(err.Error(), "Nothing was moved.") {
				t.Fatalf("unverified daemon wallet accepted: %v, %s", err, f.out.String())
			}
			// With only ML-DSA-44 coins listed, the balance shows Schnorr or ECDSA HTN before the receive address is checked.
			wantBalances := 0
			if kind == "same mnemonic in ECDSA mode, listing protected only" {
				wantBalances = 1
			}
			if f.out.Len() != 0 || f.d.balances != wantBalances || f.d.newAddresses != 0 {
				t.Fatalf("reported another wallet as this one: %s", f.out.String())
			}
		})
	}
}

// TestProtectAcceptsRestoredWallets pins that a synced wallet whose receive counter is unset is verified by its
// coins' paths: funds on receive index 0, or on change addresses only, list no receive address.
func TestProtectAcceptsRestoredWallets(t *testing.T) {
	for kind, path := range map[string]string{"receive index 0": "m/0/0", "change only": "m/1/3"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.r.conf.Yes = false
			f.d.shown = nil
			address, err := libhtnwallet.AddressWithSingleSigAddressType(f.r.conf.NetParams(), f.r.keysFile.ExtendedPublicKeys, 1, path, false, libhtnwallet.SingleSigAddressTypeP2SH)
			if err != nil {
				t.Fatal(err)
			}
			f.d.coins = &pb.GetUTXOsResponse{Utxos: []*pb.WalletUtxo{{Address: address.String(), DerivationPath: path, UtxoEntry: &pb.UtxoEntry{Amount: 200_000}}}}
			f.d.initial = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: address.String(), Available: 200_000}}}
			if err := f.r.run(); err != nil || !strings.Contains(f.out.String(), "Plan: move the 0.00200000 HTN") {
				t.Fatalf("restored wallet refused: %v, %s", err, f.out.String())
			}
		})
	}
}

// TestProtectSubmissionOutcomes pins how protect records each submission: an error that does not say whether the
// transaction was submitted keeps its ID as "outcome unknown" and stops without a rebuild, and the readout waits
// for its outputs as well; a duplicate the node already holds counts as acknowledged; totals beside an unknown
// outcome are labelled as acknowledged-only; and a rate-limited retry of the same transaction lists its ID once.
func TestProtectSubmissionOutcomes(t *testing.T) {
	timeout := errors.New("rpc error: code = DeadlineExceeded desc = context deadline exceeded")
	for _, kind := range []string{"unknown, balances read", "unknown, balances unavailable", "unknown, mined later", "unknown after acknowledged",
		"already in the mempool", "rate-limited retry", "acknowledged ID repeated", "mempool reply names another ID",
		"acknowledged under another ID", "already in the mempool, not listed"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.compounds = [][]byte{f.unsigned(t, 1, nil, nil, nil), f.unsigned(t, 2, nil, nil, nil)}
			f.d.broadcastErrors = []error{timeout}
			f.d.lostReply = true
			switch kind {
			case "unknown, balances unavailable":
				f.d.balanceHook = func(context.Context) error {
					if f.d.balances > 1 {
						return context.DeadlineExceeded
					}
					return nil
				}
			case "unknown, mined later":
				f.d.minedPerPoll = []int{0, 1}
			case "unknown after acknowledged":
				f.d.broadcastErrors = []error{nil, timeout}
			case "already in the mempool", "already in the mempool, not listed":
				f.d.broadcastErrors = []error{errors.New("Rejected transaction {id}: transaction {id} is already in the mempool")}
				f.d.unmined = kind == "already in the mempool, not listed"
			case "acknowledged ID repeated":
				// The builder hands back a transaction the node already accepted from this run.
				f.d.compounds = [][]byte{f.unsigned(t, 1, nil, nil, nil), f.unsigned(t, 1, nil, nil, nil)}
				f.d.broadcastErrors = []error{nil, errors.New("Rejected transaction {id}: transaction {id} is already in the mempool")}
				f.d.lostReply = false
			case "mempool reply names another ID":
				f.d.broadcastErrors = []error{errors.New("Rejected transaction 00: transaction 00 is already in the mempool")}
			case "acknowledged under another ID":
				f.d.broadcastErrors = nil
				f.d.replyID = "00"
			case "rate-limited retry":
				f.d.compounds = [][]byte{f.unsigned(t, 1, nil, nil, nil), f.unsigned(t, 1, nil, nil, nil)}
				f.d.broadcastErrors = []error{errors.New("Compound transaction rate limit exceeded")}
				f.d.lostReply = false
			}
			err := f.r.run()
			out := f.out.String()
			if kind == "rate-limited retry" {
				id := protectTxID(t, f.d.sent[0])
				if strings.Count(out, "id "+id) != 1 || f.d.broadcasts != 2 || strings.Contains(out, "Transaction 2:") {
					t.Fatalf("retry listed again: %v, %s", err, out)
				}
				return
			}
			last := f.d.sent[len(f.d.sent)-1]
			id := protectTxID(t, last)
			switch kind {
			case "acknowledged ID repeated":
				if err == nil || strings.Count(out, "id "+id) != 1 || !strings.Contains(out, "0.00190000 of 0.00190000 HTN in this run's outputs.") {
					t.Fatalf("one transaction counted twice: %v, %s", err, out)
				}
				return
			case "already in the mempool, not listed":
				if err == nil || !strings.Contains(out, "The node's duplicate reply for "+id+" created no new rebroadcast record in the wallet daemon.") ||
					strings.Contains(out, "re-submits lost transactions") {
					t.Fatalf("re-submission claimed: %v, %s", err, out)
				}
				return
			}
			if err == nil || f.d.creates != len(f.d.sent) {
				t.Fatalf("result %v, creates %d: %s", err, f.d.creates, out)
			}
			if kind == "already in the mempool" {
				if strings.Contains(out, "unknown") || !strings.Contains(out, "accepted: the node already has it in its mempool") ||
					!strings.Contains(out, "0.00190000 of 0.00190000 HTN in this run's outputs.") {
					t.Fatal(out)
				}
				return
			}
			if !strings.Contains(out, "outcome unknown") || !strings.Contains(out, "Outcome unknown: 0.00190000 HTN in transaction "+id) ||
				strings.Contains(out, "reply was lost") {
				t.Fatal(out)
			}
			if strings.Contains(out, "Its outputs are listed on the target.") != (kind != "unknown, balances unavailable") {
				t.Fatal(out)
			}
			if kind == "unknown after acknowledged" && !strings.Contains(out, "0.00190000 of 0.00190000 HTN in the outputs of this run's acknowledged transactions.") {
				t.Fatal(out)
			}
		})
	}
}

// TestProtectReadoutStaysInsideItsWait pins that each readout poll's timeout ends with the advertised wait, and that
// the last poll starts inside it: an arrival on that poll counts, and a stalled last poll keeps the last observation.
func TestProtectReadoutStaysInsideItsWait(t *testing.T) {
	for _, kind := range []string{"late arrival", "stalled last poll"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.sends = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
			now := time.Now()
			waitEnd := now.Add(f.r.readoutTimeout)
			f.r.now = func() time.Time { return now }
			f.r.sleep = func(delay time.Duration) { now = now.Add(delay) }
			f.d.minedPerPoll = make([]int, 15) // polls at 0, 10, ..., 140 s see nothing; the final one is at 150 s
			if kind == "late arrival" {
				f.d.minedPerPoll = append(f.d.minedPerPoll, 1)
			} else {
				f.d.unmined = true
			}
			f.d.balanceHook = func(ctx context.Context) error {
				if f.d.balances == 1 {
					return nil
				}
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > waitEnd.Sub(now)+time.Second || !now.Before(waitEnd) {
					t.Fatalf("poll %d is not inside the wait: %v left, timeout %v", f.d.balances, waitEnd.Sub(now), time.Until(deadline))
				}
				if kind == "stalled last poll" && waitEnd.Sub(now) <= 30*time.Second {
					now = waitEnd
					return context.DeadlineExceeded
				}
				return nil
			}
			err := f.r.run()
			out := f.out.String()
			if f.d.balances != 17 {
				t.Fatalf("%d balance calls, want the plan's and 16 polls", f.d.balances)
			}
			if kind == "late arrival" {
				if err != nil || !strings.Contains(out, "0.00190000 of 0.00190000 HTN in this run's outputs.") {
					t.Fatalf("result %v: %s", err, out)
				}
				return
			}
			if err == nil || !strings.Contains(out, "Balances above are from the last successful poll.") ||
				!strings.Contains(out, "Could not read the target's coins to look for this run's outputs.") {
				t.Fatalf("result %v: %s", err, out)
			}
		})
	}
}

// TestProtectReadoutSchedule pins the readout's absolute schedule: a wake after the end of the wait starts no
// poll, and slow polls do not move the final observation, which starts 30 s before the end of the wait; polling
// goes on after it while the wait lasts.
func TestProtectReadoutSchedule(t *testing.T) {
	for _, kind := range []string{"late wake", "slow polls"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.sends = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
			f.d.unmined = true
			now := time.Now()
			waitEnd := now.Add(f.r.readoutTimeout)
			f.r.now = func() time.Time { return now }
			f.r.sleep = func(delay time.Duration) {
				now = now.Add(delay)
				if kind == "late wake" {
					now = now.Add(5 * time.Minute)
				}
			}
			var starts []time.Time
			f.d.balanceHook = func(ctx context.Context) error {
				if f.d.balances == 1 {
					return nil
				}
				if ctx.Err() != nil || !now.Before(waitEnd) {
					t.Fatalf("poll %d started after the wait", f.d.balances)
				}
				starts = append(starts, now)
				if kind == "slow polls" {
					now = now.Add(3 * time.Second)
				}
				return nil
			}
			err := f.r.run()
			if err == nil || !strings.Contains(f.out.String(), "Not listed: outputs of "+protectTxID(t, f.d.sent[0])) {
				t.Fatalf("result %v: %s", err, f.out.String())
			}
			if kind == "late wake" && len(starts) != 1 {
				t.Fatalf("%d polls", len(starts))
			}
			if kind == "slow polls" {
				final := waitEnd.Add(-30 * time.Second)
				var atFinal bool
				for _, start := range starts {
					atFinal = atFinal || start.Equal(final)
				}
				if last := starts[len(starts)-1]; !atFinal || !last.After(final) || !last.Before(waitEnd) {
					t.Fatalf("no final observation 30 s before the end of the wait, or no poll after it: %v", starts)
				}
			}
		})
	}
}

// TestProtectRemainderNamesNoCause pins that the readout reports the remaining classical HTN apart from what the
// builders could select: coins reserved before the run are counted by the balance but skipped by both builders, so
// neither "became spendable during this run" nor "the whole remainder is too small to pay its fee" may be claimed.
func TestProtectRemainderNamesNoCause(t *testing.T) {
	for _, kind := range []string{"pre-existing reservation", "reserved and dust"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.initial = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: f.classical[0], Available: 200_000}}}
			f.d.compoundErr = errors.New("no spendable UTXOs for compounding")
			f.d.sendErr = errors.New("couldn't find funds to spend")
			if kind == "reserved and dust" {
				// A reserved 200_000 coin and one visible 100 sompi coin.
				f.d.initial.AddressBalances[0].Available = 200_100
				f.d.compoundErr = errors.New("need at least 2 UTXOs to compound")
				f.d.sendErr = errors.New("Insufficient funds for send all: 0.000001 available, while the fee is 0.000100")
			}
			f.d.final = f.d.initial
			err := f.r.run()
			out := f.out.String()
			if err == nil || strings.Contains(out, "became spendable") || strings.Contains(err.Error(), "is in coins too small") {
				t.Fatalf("result %v: %s", err, out)
			}
			if kind == "reserved and dust" {
				if !strings.Contains(out, "Insufficient funds for send all: 0.000001 available") || !strings.HasPrefix(err.Error(), "0.00200100 HTN remains available") {
					t.Fatalf("result %v: %s", err, out)
				}
			} else if !strings.Contains(out, "0.00200000 HTN remains available on Schnorr or ECDSA addresses, but the wallet daemon could select no coins") {
				t.Fatal(out)
			}
		})
	}
}

// TestProtectSignsECDSAInputs pins that protect signs with the keys file's signature scheme: every input of an ECDSA
// wallet's broadcast transaction must verify against the ECDSA script it spends.
func TestProtectSignsECDSAInputs(t *testing.T) {
	f := newProtectFixture(t)
	params := f.r.conf.NetParams()
	f.r.keysFile.ECDSA = true
	first, err := libhtnwallet.AddressWithSingleSigAddressType(params, f.r.keysFile.ExtendedPublicKeys, 1, "m/0/1", true, libhtnwallet.SingleSigAddressTypeP2PK)
	if err != nil {
		t.Fatal(err)
	}
	f.d.shown = []string{first.String()}
	f.d.coins = &pb.GetUTXOsResponse{Utxos: []*pb.WalletUtxo{{Address: first.String(), DerivationPath: "m/0/1", UtxoEntry: &pb.UtxoEntry{Amount: 200_000}}}}
	f.d.initial = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: first.String(), Available: 200_000}}}
	script, err := txscript.PayToAddrScript(first)
	if err != nil {
		t.Fatal(err)
	}
	f.d.sends = [][]byte{f.unsigned(t, 1, first, nil, nil)}
	if err := f.r.run(); err != nil {
		t.Fatalf("%v: %s", err, f.out.String())
	}
	if len(f.d.sent) != 1 {
		t.Fatalf("%d transactions sent", len(f.d.sent))
	}
	tx, err := libhtnwallet.ExtractTransaction(f.d.sent[0], true)
	if err != nil {
		t.Fatal(err)
	}
	for i := range tx.Inputs {
		tx.Inputs[i].UTXOEntry = utxo.NewUTXOEntry(200_000, script, false, 1)
		vm, err := txscript.NewEngine(script, tx, i, txscript.ScriptNoFlags, nil, nil, nil, &consensushashing.SighashReusedValues{})
		if err != nil {
			t.Fatal(err)
		}
		if err := vm.Execute(); err != nil {
			t.Fatalf("input %d does not verify against its ECDSA script: %v", i, err)
		}
	}
}

// TestProtectAmountIsExact pins that amounts print exactly: 10,000,000,000,000,001 sompi is not a float64.
func TestProtectAmountIsExact(t *testing.T) {
	for amount, want := range map[uint64]string{0: "0.00000000", 1: "0.00000001", 190_000: "0.00190000", 10_000_000_000_000_001: "100000000.00000001"} {
		if got := protectAmount(amount); got != want {
			t.Errorf("protectAmount(%d) = %s, want %s", amount, got, want)
		}
	}
}

// TestProtectRefusesForeignInputsAndHighFees pins that protect checks every returned transaction itself before
// signing: an input on an address the plan did not list (here another address of the same wallet), or a fee above
// what the wallet daemon pays, is refused without signing or broadcasting.
func TestProtectRefusesForeignInputsAndHighFees(t *testing.T) {
	for _, kind := range []string{"unlisted source", "high fee", "standard-mass fee", "daemon fee", "pre-signed input", "wrapping amounts", "extra output", "lock time", "payload", "data subnetwork", "zero threshold", "two keys", "other key"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			switch kind {
			case "unlisted source":
				unlisted, err := libhtnwallet.AddressWithSingleSigAddressType(f.r.conf.NetParams(), f.r.keysFile.ExtendedPublicKeys, 1, "m/0/5", false, libhtnwallet.SingleSigAddressTypeP2PK)
				if err != nil {
					t.Fatal(err)
				}
				f.d.compounds = [][]byte{f.unsigned(t, 1, unlisted, nil, nil)}
			case "high fee":
				f.d.compounds = [][]byte{f.unsignedPaying(t, 1, nil, nil, nil, 189_999)} // 10_001 sompi for one P2PK input
			case "standard-mass fee":
				// The relay minimum for a standard-limit mass, far above what this transaction's own mass needs.
				f.d.compounds = [][]byte{f.unsignedPaying(t, 1, nil, nil, nil, 100_000)}
			case "daemon fee":
				f.d.compounds = [][]byte{f.unsignedPaying(t, 1, nil, nil, nil, 190_000)}
			case "pre-signed input":
				// A daemon-supplied signature would leave the signer nothing to sign on this input.
				tx, err := serialization.DeserializePartiallySignedTransaction(f.unsigned(t, 1, nil, nil, nil))
				if err != nil {
					t.Fatal(err)
				}
				tx.PartiallySignedInputs[0].PubKeySignaturePairs[0].Signature = bytes.Repeat([]byte{1}, 64)
				presigned, err := serialization.SerializePartiallySignedTransaction(tx)
				if err != nil {
					t.Fatal(err)
				}
				f.d.compounds = [][]byte{presigned}
			case "wrapping amounts":
				// Two inputs whose sum wraps to 200,000 sompi would pass a plain sum as a 10,000 sompi fee.
				tx, err := serialization.DeserializePartiallySignedTransaction(f.unsignedPaying(t, 1, nil, nil, nil, 190_000))
				if err != nil {
					t.Fatal(err)
				}
				second := *tx.PartiallySignedInputs[0]
				secondPrevious := *second.PrevOutput
				secondPrevious.Value = 300_000
				second.PrevOutput = &secondPrevious
				tx.PartiallySignedInputs[0].PrevOutput.Value = ^uint64(0) - 100_000 + 1 // 2^64 - 100_000
				tx.PartiallySignedInputs = append(tx.PartiallySignedInputs, &second)
				secondInput := *tx.Tx.Inputs[0]
				secondInput.PreviousOutpoint.Index = 1
				tx.Tx.Inputs = append(tx.Tx.Inputs, &secondInput)
				modified, err := serialization.SerializePartiallySignedTransaction(tx)
				if err != nil {
					t.Fatal(err)
				}
				f.d.compounds = [][]byte{modified}
			case "extra output", "lock time", "payload", "data subnetwork":
				tx, err := serialization.DeserializePartiallySignedTransaction(f.unsigned(t, 1, nil, nil, nil))
				if err != nil {
					t.Fatal(err)
				}
				if kind == "extra output" {
					// A zero-value output to the target adds mass, and so fee room, without changing the amounts.
					extra := *tx.Tx.Outputs[0]
					extra.Value = 0
					tx.Tx.Outputs = append(tx.Tx.Outputs, &extra)
				} else if kind == "lock time" {
					tx.Tx.LockTime = 1 << 40
				} else if kind == "payload" {
					tx.Tx.Payload = []byte(`{"a":1}`)
				} else {
					tx.Tx.SubnetworkID = externalapi.DomainSubnetworkID{2}
				}
				modified, err := serialization.SerializePartiallySignedTransaction(tx)
				if err != nil {
					t.Fatal(err)
				}
				f.d.compounds = [][]byte{modified}
			case "zero threshold", "two keys", "other key":
				// Inputs the signer would leave unsigned by this wallet, which the node could still accept.
				tx, err := serialization.DeserializePartiallySignedTransaction(f.unsigned(t, 1, nil, nil, nil))
				if err != nil {
					t.Fatal(err)
				}
				input := tx.PartiallySignedInputs[0]
				switch kind {
				case "zero threshold":
					input.MinimumSignatures = 0
				case "two keys":
					input.PubKeySignaturePairs = append(input.PubKeySignaturePairs, &serialization.PubKeySignaturePair{ExtendedPublicKey: input.PubKeySignaturePairs[0].ExtendedPublicKey})
				case "other key":
					input.DerivationPath = "m/0/2"
				}
				modified, err := serialization.SerializePartiallySignedTransaction(tx)
				if err != nil {
					t.Fatal(err)
				}
				f.d.compounds = [][]byte{modified}
			}
			signs := 0
			_, err, stopped := f.r.move(f.classical, f.d.target, func(unsigned []byte) ([]byte, error) {
				signs++
				return nil, errors.New("signing stopped by the test")
			})
			if kind == "daemon fee" {
				if signs != 1 {
					t.Fatalf("the daemon's own fee was refused: %v", err)
				}
				return
			}
			if err == nil || !stopped || signs != 0 || f.d.broadcasts != 0 {
				t.Fatalf("unchecked transaction reached signing: %v, signs %d", err, signs)
			}
			want := map[string]string{"pre-signed input": "protect refused an input that is already signed",
				"wrapping amounts": "protect refused invalid transaction amounts",
				"extra output":     "protect refused a transaction that is not a plain payment",
				"lock time":        "protect refused a transaction that is not a plain payment",
				"payload":          "protect refused a transaction that is not a plain payment", "data subnetwork": "protect refused a transaction that is not a plain payment",
				"zero threshold": "protect refused an input that is not single-signature", "two keys": "protect refused an input that is not single-signature",
				"other key": "protect refused an input whose key this wallet does not derive at its path"}[kind]
			if want != "" && err.Error() != want {
				t.Fatalf("refused for another reason: %v", err)
			}
		})
	}
}

// TestProtectReadoutKeepsTheFinalObservation pins that a poll before the final observation is budgeted to end when
// that observation starts, so a slow one is cut short instead of taking its place, and that polling continues after
// the final observation, so an arrival in the last 30 s of the wait still counts.
func TestProtectReadoutKeepsTheFinalObservation(t *testing.T) {
	for _, kind := range []string{"early poll cut at the final slot", "arrival after the final slot"} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.sends = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
			now := time.Now()
			waitEnd := now.Add(f.r.readoutTimeout)
			finalStart := waitEnd.Add(-30 * time.Second)
			f.r.now = func() time.Time { return now }
			f.r.sleep = func(delay time.Duration) { now = now.Add(delay) }
			// The successful polls up to 140 s, or up to 150 s, list nothing.
			if kind == "early poll cut at the final slot" {
				f.d.minedPerPoll = append(make([]int, 14), 1)
			} else {
				f.d.minedPerPoll = append(make([]int, 16), 1)
			}
			f.d.balanceHook = func(ctx context.Context) error {
				if f.d.balances == 1 {
					return nil
				}
				deadline, _ := ctx.Deadline()
				if now.Before(finalStart) && time.Until(deadline) > finalStart.Sub(now)+time.Second {
					t.Errorf("poll %d with %v left may run into the final observation (timeout %v)", f.d.balances,
						waitEnd.Sub(now), time.Until(deadline))
				}
				if kind == "early poll cut at the final slot" && now.Equal(finalStart.Add(-10*time.Second)) {
					now = finalStart // the RPC stalls until its timeout
					return context.DeadlineExceeded
				}
				return nil
			}
			err := f.r.run()
			out := f.out.String()
			if err != nil || !strings.Contains(out, "0.00190000 of 0.00190000 HTN in this run's outputs.") {
				t.Fatalf("result %v: %s", err, out)
			}
			want := 17 // the plan's balance, 15 polls up to 140 s and the final one at 150 s
			if kind == "arrival after the final slot" {
				want = 18 // and one more at 160 s
			}
			if f.d.balances != want {
				t.Fatalf("%d balance calls, want %d", f.d.balances, want)
			}
		})
	}
}

// TestProtectMLDSA44OnlyWallet pins that a restored wallet whose coins are all on ML-DSA-44 addresses, and which lists
// no receive address, is still verified by its first coin when there is nothing to move, and that the help says
// which networks protect cannot tell apart.
func TestProtectMLDSA44OnlyWallet(t *testing.T) {
	f := newProtectFixture(t)
	f.d.shown = nil
	protected, err := libhtnwallet.MLDSA44Address(f.r.conf.NetParams(), f.r.keysFile.MLDSA44.ExternalPublicKeyHashes[2])
	if err != nil {
		t.Fatal(err)
	}
	f.d.coins = &pb.GetUTXOsResponse{Utxos: []*pb.WalletUtxo{{Address: protected.String(), DerivationPath: "m/0/2", UtxoEntry: &pb.UtxoEntry{Amount: 300_000}}}}
	f.d.initial = &pb.GetBalanceResponse{AddressBalances: []*pb.AddressBalances{{Address: protected.String(), Available: 300_000}}}
	if err := f.r.run(); err != nil || f.out.String() != "Nothing to protect: no HTN on Schnorr or ECDSA addresses.\n" {
		t.Fatalf("result %v: %s", err, f.out.String())
	}
	stdout, stderr, _ := runWalletCLI(t, "", protectSubCmd, "--help")
	if help := strings.Join(strings.Fields(stdout+stderr), " "); !strings.Contains(help, "with the same signature type, by its addresses; "+
		"these do not tell apart networks that share an address prefix (the testnets; mainnet and devnet), so start the daemon on the network given to protect. "+
		"The daemon decides which network funds move on. On any network, each transaction pays only its fee and the new address "+
		"this wallet's mnemonic was just shown to sign for, so the wrong network cannot send funds to anyone else.") {
		t.Fatalf("help: %s", help)
	}
}

// TestProtectReadoutOutlastsTransientErrors pins that a failed poll does not end the wait: the next poll follows
// the schedule, and an arrival listed after the final observation's start still counts.
func TestProtectReadoutOutlastsTransientErrors(t *testing.T) {
	for kind, failAt := range map[string]time.Duration{"error before the final slot": 20 * time.Second, "error at the final slot": 150 * time.Second} {
		t.Run(kind, func(t *testing.T) {
			f := newProtectFixture(t)
			f.d.sends = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
			now := time.Now()
			start := now
			f.r.now = func() time.Time { return now }
			f.r.sleep = func(delay time.Duration) { now = now.Add(delay) }
			f.d.minedPerPoll = append(make([]int, 15), 1) // the successful polls up to 150 s list nothing; 160 s lists it
			f.d.balanceHook = func(context.Context) error {
				if f.d.balances > 1 && now.Sub(start) == failAt {
					return errors.New("rpc error: code = Unavailable desc = transport is closing")
				}
				return nil
			}
			err := f.r.run()
			out := f.out.String()
			if err != nil || !strings.Contains(out, "0.00190000 of 0.00190000 HTN in this run's outputs.") || strings.Contains(out, "Could not read") {
				t.Fatalf("result %v: %s", err, out)
			}
			if f.d.balances != 18 { // the plan's balance and polls at 0, 10, ..., 160 s
				t.Fatalf("%d balance calls", f.d.balances)
			}
		})
	}
}

// TestProtectCappedRestoredWallet pins the refusal for a restored wallet whose capped listing shows only ML-DSA-44
// coins while its balance shows Schnorr HTN, and whose unset receive counter leaves no receive address: protect
// moves nothing and names the step that makes the wallet checkable, after which the plan follows.
func TestProtectCappedRestoredWallet(t *testing.T) {
	f := newProtectFixture(t)
	f.r.conf.Yes = false
	f.r.conf.DaemonAddress = "localhost:8082"
	f.d.shown = nil
	protected, err := libhtnwallet.MLDSA44Address(f.r.conf.NetParams(), f.r.keysFile.MLDSA44.ExternalPublicKeyHashes[2])
	if err != nil {
		t.Fatal(err)
	}
	f.d.coins = &pb.GetUTXOsResponse{Utxos: []*pb.WalletUtxo{{Address: protected.String(), DerivationPath: "m/0/2", UtxoEntry: &pb.UtxoEntry{Amount: 300_000}}}}
	err = f.r.run()
	// The step must reach the daemon protect used, not new-address's default one.
	if err == nil || !strings.Contains(err.Error(), "Run htnwallet new-address --daemonaddress localhost:8082 once, then run protect again.") ||
		f.out.Len() != 0 || f.d.newAddresses != 0 || f.d.creates != 0 {
		t.Fatalf("result %v: %s", err, f.out.String())
	}
	first, err := libhtnwallet.AddressWithSingleSigAddressType(f.r.conf.NetParams(), f.r.keysFile.ExtendedPublicKeys, 1, "m/0/1", false, libhtnwallet.SingleSigAddressTypeP2PK)
	if err != nil {
		t.Fatal(err)
	}
	f.d.shown = []string{first.String()} // after htnwallet new-address
	f.d.balances = 0
	if err := f.r.run(); err != nil || !strings.Contains(f.out.String(), "Plan: move the 0.00600000 HTN") {
		t.Fatalf("after new-address: %v, %s", err, f.out.String())
	}
}

// TestProtectReadoutObservesTheLastInterval pins that the readout's last poll comes shortly before the end of the
// wait, with time left for its RPCs, so an output first listed in the wait's final 10 s still counts.
func TestProtectReadoutObservesTheLastInterval(t *testing.T) {
	f := newProtectFixture(t)
	f.d.sends = [][]byte{f.unsigned(t, 1, nil, nil, nil)}
	now := time.Now()
	waitEnd := now.Add(f.r.readoutTimeout)
	f.r.now = func() time.Time { return now }
	f.r.sleep = func(delay time.Duration) { now = now.Add(delay) }
	f.d.minedPerPoll = append(make([]int, 18), 1) // polls at 0, 10, ..., 170 s list nothing
	f.d.balanceHook = func(ctx context.Context) error {
		if deadline, _ := ctx.Deadline(); f.d.balances > 1 && (!now.Before(waitEnd) || time.Until(deadline) > waitEnd.Sub(now)+time.Second) {
			t.Fatalf("poll %d is not inside the wait", f.d.balances)
		}
		return nil
	}
	err := f.r.run()
	out := f.out.String()
	if err != nil || !strings.Contains(out, "0.00190000 of 0.00190000 HTN in this run's outputs.") {
		t.Fatalf("result %v: %s", err, out)
	}
	if left := waitEnd.Sub(now); f.d.balances != 20 || left > 10*time.Second || left < 5*time.Second {
		t.Fatalf("%d balance calls, last poll %v before the end", f.d.balances, left)
	}
}
