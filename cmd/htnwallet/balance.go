package main

import (
	"context"
	"fmt"

	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/client"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/daemon/pb"
	"github.com/HoosatNetwork/HTND/v2/cmd/htnwallet/utils"
)

func balance(conf *balanceConfig) error {
	daemonClient, tearDown, err := client.Connect(conf.DaemonAddress)
	if err != nil {
		return err
	}
	defer tearDown()

	ctx, cancel := context.WithTimeout(context.Background(), daemonTimeout)
	defer cancel()
	response, err := daemonClient.GetBalance(ctx, &pb.GetBalanceRequest{})
	if err != nil {
		return err
	}

	pendingSuffix := ""
	if response.Pending > 0 {
		pendingSuffix = " (pending)"
	}
	if conf.Verbose {
		pendingSuffix = ""
		println("Address                                                                       Available              Pending")
		println("------------------------------------------------------------------------------------------------------------")
		for _, addressBalance := range addressesWithBalance(response.AddressBalances) {
			fmt.Printf("%s %s %s\n", addressBalance.Address, utils.FomatHSAT(addressBalance.Available), utils.FomatHSAT(addressBalance.Pending))
		}
		println("------------------------------------------------------------------------------------------------------------")
		print("                                                 ")
	}
	fmt.Printf("Total balance, HTN %s  %s%s\n", utils.FomatHSAT(response.Available), utils.FomatHSAT(response.Pending), pendingSuffix)

	return nil
}

// addressesWithBalance drops the rows of addresses that hold nothing. The daemon also watches addresses
// that hold no coin: issued ones (all three forms of a new receive address, change addresses) and
// spent-out ones. Their rows are empty, and a daemon restart drops them.
func addressesWithBalance(rows []*pb.AddressBalances) []*pb.AddressBalances {
	shown := make([]*pb.AddressBalances, 0, len(rows))
	for _, row := range rows {
		if row.Available != 0 || row.Pending != 0 {
			shown = append(shown, row)
		}
	}
	return shown
}
