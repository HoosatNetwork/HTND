package rpchandlers

import (
	"testing"

	"github.com/HoosatNetwork/HTND/v2/app/rpc/rpccontext"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/consensushashing"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
)

// verdictConsensus has a chain in which one chain block merged the transaction, accepted or rejected.
type verdictConsensus struct {
	*longChainConsensus
	transaction  *externalapi.DomainTransaction
	mergedAt     int
	acceptedThen bool
}

func (c *verdictConsensus) GetBlockAcceptanceData(blockHash *externalapi.DomainHash) (externalapi.AcceptanceData, error) {
	if c.mergedAt < 0 || !blockHash.Equal(c.chain[c.mergedAt]) {
		return externalapi.AcceptanceData{}, nil
	}
	return externalapi.AcceptanceData{{
		BlockHash: blockHash,
		TransactionAcceptanceData: []*externalapi.TransactionAcceptanceData{
			{Transaction: c.transaction, IsAccepted: c.acceptedThen},
		},
	}}, nil
}

type verdictDomain struct {
	longChainDomain
	consensus *verdictConsensus
}

func (d verdictDomain) Consensus() externalapi.Consensus { return d.consensus }

// TestTransactionAcceptanceSearchBoundaries pins the edges of the search for the chain block that
// merged a transaction: the last chain block searched and the first one past it, and a rejection on a
// chain that ends within the search and on one that goes past it.
func TestTransactionAcceptanceSearchBoundaries(t *testing.T) {
	const searched = maxChainBlocksSearchedForAcceptance
	transaction := &externalapi.DomainTransaction{Payload: []byte("merged")}
	transactionID := consensushashing.TransactionID(transaction)

	tests := []struct {
		name                  string
		chainLength, mergedAt int
		acceptedThen          bool
		wantAccepting         int // index of the reported chain block, -1 for none
		wantAccepted          bool
		wantInconclusive      bool
	}{
		{name: "accepted by the last block searched", chainLength: searched + 1, mergedAt: searched - 1,
			acceptedThen: true, wantAccepting: searched - 1, wantAccepted: true},
		{name: "accepted by the first block past the search", chainLength: searched + 1, mergedAt: searched,
			acceptedThen: true, wantAccepting: -1, wantInconclusive: true},
		{name: "rejected, chain ends at the search limit", chainLength: searched, mergedAt: 0,
			wantAccepting: 0},
		{name: "rejected, chain goes past the search limit", chainLength: searched + 1, mergedAt: 0,
			wantAccepting: -1, wantInconclusive: true},
		{name: "not merged, chain ends at the search limit", chainLength: searched, mergedAt: -1,
			wantAccepting: -1},
		{name: "not merged, chain goes past the search limit", chainLength: searched + 1, mergedAt: -1,
			wantAccepting: -1, wantInconclusive: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fakeConsensus := &verdictConsensus{longChainConsensus: newLongChainConsensus(test.chainLength),
				transaction: transaction, mergedAt: test.mergedAt, acceptedThen: test.acceptedThen}
			context := &rpccontext.Context{Config: config.DefaultConfig(), Domain: verdictDomain{consensus: fakeConsensus}}

			acceptance, err := findTransactionAcceptance(context, &externalapi.DomainHash{}, transactionID)
			if err != nil {
				t.Fatalf("findTransactionAcceptance: %+v", err)
			}
			var wantAccepting *externalapi.DomainHash
			if test.wantAccepting >= 0 {
				wantAccepting = fakeConsensus.chain[test.wantAccepting]
			}
			gotAcceptingOK := (acceptance.acceptingBlock == nil && wantAccepting == nil) ||
				(acceptance.acceptingBlock != nil && acceptance.acceptingBlock.Equal(wantAccepting))
			if !gotAcceptingOK || acceptance.accepted != test.wantAccepted || acceptance.inconclusive != test.wantInconclusive {
				t.Fatalf("got accepting block %v, accepted %t, inconclusive %t; want block %v, accepted %t, inconclusive %t",
					acceptance.acceptingBlock, acceptance.accepted, acceptance.inconclusive,
					wantAccepting, test.wantAccepted, test.wantInconclusive)
			}
		})
	}
}
