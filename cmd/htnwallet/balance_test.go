package main

import (
	"testing"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/pb"
)

func TestAddressesWithBalance(t *testing.T) {
	rows := []*pb.AddressBalances{
		{Address: "empty-p2pkh"},
		{Address: "available", Available: 5},
		{Address: "empty-p2sh"},
		{Address: "pending", Pending: 7},
		{Address: "both", Available: 1, Pending: 2},
	}
	got := addressesWithBalance(rows)
	want := []string{"available", "pending", "both"}
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d", len(got), len(want))
	}
	for i, row := range got {
		if row.Address != want[i] {
			t.Errorf("row %d: got %s, want %s", i, row.Address, want[i])
		}
	}
	if len(addressesWithBalance(nil)) != 0 {
		t.Error("nil input must give no rows")
	}
}
