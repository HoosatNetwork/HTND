package server

import (
	"testing"

	"github.com/HoosatNetwork/HTND/v2/app/appmessage"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/pb"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/libhtnwallet"
	"github.com/HoosatNetwork/HTND/v2/domain/dagconfig"
)

// TestProtectIdentityFromCoinPaths runs the daemon's listing of a restored wallet - receive index 0, change only, an
// ML-DSA-44 coin - with the keys file's counters unset, and pins what htnwallet protect relies on: ShowAddresses lists
// nothing, GetUTXOs labels each coin with its path, and keys.File.OwnsAddressAt accepts every coin for this wallet
// on its network, but not for another wallet or another network.
func TestProtectIdentityFromCoinPaths(t *testing.T) {
	for name, found := range map[string]*walletAddress{
		"restored receive index 0": {index: 0, keyChain: libhtnwallet.ExternalKeychain},
		"change only":              {index: 2, keyChain: libhtnwallet.InternalKeychain},
		"ML-DSA-44 change coin":    {index: 1, keyChain: libhtnwallet.InternalKeychain, mldsa44: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newMLWallet(t, 1, 1) // mainnet
			s := w.s
			s.nextSyncStartIndex = 1000
			s.firstSyncDone.Store(true)
			address := w.address(t, found)
			// As the scan discovers it: tracked, without a counter of the keys file being raised.
			if err := s.updateAddressesAndLastUsedIndexes(walletAddressSet{address.String(): found},
				&appmessage.GetUsableAddressesResponseMessage{Addresses: []string{address.String()}}); err != nil {
				t.Fatal(err)
			}
			if s.keysFile.LastUsedExternalIndex() != 0 {
				t.Fatalf("receive counter raised to %d", s.keysFile.LastUsedExternalIndex())
			}
			node := &coinNode{}
			node.coins = append(node.coins, testNodeCoin(t, address, 1, 500_000, 1))
			connectCoinNode(t, s, node)

			shown, err := s.ShowAddresses(t.Context(), &pb.ShowAddressesRequest{AddressType: pb.AddressType_ADDRESS_TYPE_P2PK})
			if err != nil || len(shown.Address) != 0 {
				t.Fatalf("ShowAddresses: %v, %v", shown, err)
			}
			coins, err := s.GetUTXOs(t.Context(), &pb.GetUTXOsRequest{})
			if err != nil || len(coins.Utxos) != 1 {
				t.Fatalf("GetUTXOs: %v, %v", coins, err)
			}
			coin := coins.Utxos[0]
			if owned, err := s.keysFile.OwnsAddressAt(&dagconfig.MainnetParams, coin.DerivationPath, coin.Address); err != nil || !owned {
				t.Fatalf("this wallet's coin %s at %s not recognised: %v", coin.Address, coin.DerivationPath, err)
			}
			if owned, err := s.keysFile.OwnsAddressAt(&dagconfig.TestnetParams, coin.DerivationPath, coin.Address); err != nil || owned {
				t.Fatalf("a mainnet coin was taken for a testnet wallet's: %v", err)
			}
			other := newMLWallet(t, 1, 1)
			if owned, err := other.s.keysFile.OwnsAddressAt(&dagconfig.MainnetParams, coin.DerivationPath, coin.Address); err != nil || owned {
				t.Fatalf("another wallet's coin was taken for this one's: %v", err)
			}
		})
	}
}
