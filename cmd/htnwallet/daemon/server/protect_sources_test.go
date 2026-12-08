package server

import (
	"testing"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/pb"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet/serialization"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/txscript"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/utxo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// protect names only classical sources, even though its native ML-DSA-44 destination would otherwise
// allow protected inputs. Pin both builders, including ML-DSA-44 at the same path as a source.
func TestProtectSourcesExcludeMLDSA44(t *testing.T) {
	w := newMLWallet(t, 1, 1)
	classical := &walletAddress{index: 1, keyChain: libhtnwallet.ExternalKeychain}
	ml := &walletAddress{index: 2, keyChain: libhtnwallet.ExternalKeychain, mldsa44: true}
	mlSameIndex := &walletAddress{index: 1, keyChain: libhtnwallet.ExternalKeychain, mldsa44: true}
	mlP2SH := &walletAddress{index: 2, keyChain: libhtnwallet.InternalKeychain, mldsa44: true, mldsa44Form: libhtnwallet.MLDSA44AddressFormP2SH}
	w.fund(t, coinSpec{classical, 200_000}, coinSpec{classical, 300_000},
		coinSpec{ml, 1_000_000}, coinSpec{mlSameIndex, 500_000}, coinSpec{mlP2SH, 400_000})
	source := w.address(t, classical).String()
	w.s.addressSet[source] = classical
	target := w.address(t, ml)

	t.Run("compound", func(t *testing.T) {
		// Use a distinct pointer, as the RPC's address lookup does; equality must compare values.
		from := *classical
		selected, _, err := w.s.selectUTXOsForCompoundingAt(feeTestVirtualDAAScore, []*walletAddress{&from}, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(selected) != 2 {
			t.Fatalf("selected %d inputs, want 2", len(selected))
		}
		for _, coin := range selected {
			if libhtnwallet.IsMLDSA44Coin(coin.UTXOEntry.ScriptPublicKey().Script, coin.RedeemScript) {
				t.Fatal("compound selected a protected coin")
			}
		}
	})
	t.Run("send-all", func(t *testing.T) {
		send, err := w.s.buildSendTransaction(target, 0, true, []string{source}, true, nil, feeTestVirtualDAAScore, nil)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := serialization.DeserializePartiallySignedTransaction(send.transaction)
		if err != nil {
			t.Fatal(err)
		}
		if len(tx.PartiallySignedInputs) != 2 {
			t.Fatalf("selected %d inputs, want 2", len(tx.PartiallySignedInputs))
		}
		for _, input := range tx.PartiallySignedInputs {
			if libhtnwallet.IsMLDSA44Input(input) {
				t.Fatal("send-all selected a protected coin")
			}
		}
		script, err := txscript.PayToAddrScript(target)
		if err != nil {
			t.Fatal(err)
		}
		if len(tx.Tx.Outputs) != 1 || !tx.Tx.Outputs[0].ScriptPublicKey.Equal(script) || tx.Tx.Outputs[0].Value != 480_000 {
			t.Fatalf("send-all did not pay exactly the target: %+v", tx.Tx.Outputs)
		}
		if send.change != nil {
			t.Fatal("send-all allocated change")
		}
	})
}

// The three secp256k1 forms of a key share one derivation path, which is what a from address resolves to. protect
// lists only the forms holding coins when the user confirms, so with the exactFromAddresses request field both builders
// must leave a coin on another form of a listed key alone; without it, other commands keep spending the whole path.
func TestProtectSourcesExactAddress(t *testing.T) {
	w := newMLWallet(t, 1, 1)
	classical := &walletAddress{index: 1, keyChain: libhtnwallet.ExternalKeychain}
	w.fund(t, coinSpec{classical, 200_000}, coinSpec{classical, 300_000})
	source := w.address(t, classical).String()
	forms, err := libhtnwallet.WalletAddressesAtPath(w.params, w.s.keysFile.ExtendedPublicKeys, w.s.keysFile.MinimumSignatures,
		w.s.walletAddressPath(classical), false)
	if err != nil {
		t.Fatal(err)
	}
	if forms[0].String() != source {
		t.Fatalf("the fixture's coins are not on the P2PK form")
	}
	sibling, err := txscript.PayToAddrScript(forms[1]) // P2PKH of the same key
	if err != nil {
		t.Fatal(err)
	}
	w.s.utxosSortedByAmount = append(w.s.utxosSortedByAmount, &walletUTXO{
		Outpoint: &externalapi.DomainOutpoint{
			TransactionID: *externalapi.NewDomainTransactionIDFromByteArray(&[externalapi.DomainHashSize]byte{9}),
		},
		UTXOEntry: utxo.NewUTXOEntry(1_000_000, sibling, false, 1),
		address:   classical,
	})
	w.s.addressSet[source] = classical
	target := w.address(t, &walletAddress{index: 2, keyChain: libhtnwallet.ExternalKeychain, mldsa44: true})

	for _, exact := range []map[string]bool{exactFromAddresses(true, []string{source}), exactFromAddresses(false, []string{source})} {
		want := uint64(500_000)
		if exact == nil {
			want = 1_500_000 // the path's coins, the other form included
		}
		from := *classical
		selected, _, err := w.s.selectUTXOsForCompoundingAt(feeTestVirtualDAAScore, []*walletAddress{&from}, target, exact)
		if err != nil {
			t.Fatal(err)
		}
		var compound uint64
		for _, coin := range selected {
			compound += coin.UTXOEntry.Amount()
		}
		send, err := w.s.buildSendTransaction(target, 0, true, []string{source}, true, nil, feeTestVirtualDAAScore, exact)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := serialization.DeserializePartiallySignedTransaction(send.transaction)
		if err != nil {
			t.Fatal(err)
		}
		var sendAll uint64
		for _, input := range tx.PartiallySignedInputs {
			sendAll += input.PrevOutput.Value
		}
		if compound != want || sendAll != want {
			t.Fatalf("exact %v: compound spent %d, send-all %d, want %d each", exact, compound, sendAll, want)
		}
	}
}

// exactFromAddresses with no from address would mean the whole wallet; both handlers refuse it before selecting
// or reserving anything.
func TestExactFromAddressesNeedsSources(t *testing.T) {
	w := newMLWallet(t, 1, 1)
	classical := &walletAddress{index: 1, keyChain: libhtnwallet.ExternalKeychain}
	w.fund(t, coinSpec{classical, 200_000}, coinSpec{classical, 300_000})
	target := w.address(t, &walletAddress{index: 2, keyChain: libhtnwallet.ExternalKeychain, mldsa44: true}).String()
	_, sendErr := w.s.CreateUnsignedTransactions(t.Context(), &pb.CreateUnsignedTransactionsRequest{
		Address: target, IsSendAll: true, ExactFromAddresses: true})
	_, compoundErr := w.s.CreateUnsignedCompoundTransaction(t.Context(), &pb.CreateUnsignedCompoundTransactionRequest{
		Address: target, ExactFromAddresses: true})
	for name, err := range map[string]error{"send": sendErr, "compound": compoundErr} {
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v, want InvalidArgument", name, err)
		}
	}
	if len(w.s.usedOutpoints) != 0 {
		t.Fatalf("%d inputs reserved", len(w.s.usedOutpoints))
	}
}

// A compound that cannot pay its flat fee drops its smallest coin, not the last one selected: with 13,000, 13,000
// and 1,000 sompi the two larger coins pay the 20,000 sompi fee and leave a 6,000 sompi output.
func TestCompoundDropsTheSmallestUnfundedCoin(t *testing.T) {
	w := newMLWallet(t, 1, 1)
	classical := &walletAddress{index: 1, keyChain: libhtnwallet.ExternalKeychain}
	ml := &walletAddress{index: 2, keyChain: libhtnwallet.ExternalKeychain, mldsa44: true}
	w.fund(t, coinSpec{classical, 13_000}, coinSpec{classical, 13_000}, coinSpec{classical, 1_000})
	target := w.address(t, ml)

	selected, _, err := w.s.selectUTXOsForCompoundingAt(feeTestVirtualDAAScore, []*walletAddress{classical}, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 2 || selected[0].UTXOEntry.Amount() != 13_000 || selected[1].UTXOEntry.Amount() != 13_000 {
		t.Fatalf("selected %d inputs, want the two 13,000 sompi coins", len(selected))
	}
	unsigned, _, err := w.s.buildCompoundTransactionWithinStandardMass(selected, target)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := serialization.DeserializePartiallySignedTransaction(unsigned)
	if err != nil {
		t.Fatal(err)
	}
	if len(tx.Tx.Outputs) != 1 || tx.Tx.Outputs[0].Value != 6_000 {
		t.Fatalf("compound pays %+v, want one 6,000 sompi output", tx.Tx.Outputs)
	}

	// The builder drops the same coin on its own, whatever order it gets the coins in.
	coins := w.s.utxosSortedByAmount
	all := make([]*libhtnwallet.UTXO, 0, len(coins))
	for _, coin := range coins {
		u, err := w.s.libhtnwalletUTXO(coin.Outpoint, coin.UTXOEntry, coin.address)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, u)
	}
	for _, order := range [][]int{{0, 1, 2}, {2, 1, 0}, {1, 0, 2}} {
		ordered := []*libhtnwallet.UTXO{all[order[0]], all[order[1]], all[order[2]]}
		_, used, err := w.s.buildCompoundTransactionWithinStandardMass(ordered, target)
		if err != nil {
			t.Fatalf("order %v: %v", order, err)
		}
		if len(used) != 2 || used[0].UTXOEntry.Amount() != 13_000 || used[1].UTXOEntry.Amount() != 13_000 {
			t.Fatalf("order %v: builder kept %d coins, want the two 13,000 sompi coins", order, len(used))
		}
		if len(ordered) != 3 {
			t.Fatal("the builder changed its caller's slice")
		}
	}
}
