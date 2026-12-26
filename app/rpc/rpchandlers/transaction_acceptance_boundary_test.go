package rpchandlers

import (
	"testing"

	"github.com/HoosatNetwork/HTND/v2/app/rpc/rpccontext"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/consensushashing"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
	"github.com/pkg/errors"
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

// prunedParentConsensus is verdictConsensus for a containing block whose selected parent was pruned:
// its selected parent chain meets the virtual's only at the virtual genesis.
type prunedParentConsensus struct {
	*verdictConsensus
	containingBlock *externalapi.DomainHash
	pruningPoint    int
	pruningPointErr error
}

func (c *prunedParentConsensus) GetVirtualSelectedParentChainFromBlockWithLimit(blockHash *externalapi.DomainHash,
	maxAdded, maxRemoved uint64,
) (*externalapi.SelectedChainPath, error) {
	if blockHash.Equal(c.containingBlock) {
		return nil, errors.Wrapf(model.ErrChainMeetsAtVirtualGenesis, "block %s", blockHash)
	}
	return c.verdictConsensus.GetVirtualSelectedParentChainFromBlockWithLimit(blockHash, maxAdded, maxRemoved)
}

func (c *prunedParentConsensus) PruningPoint() (*externalapi.DomainHash, error) {
	if c.pruningPointErr != nil {
		return nil, c.pruningPointErr
	}
	return c.chain[c.pruningPoint], nil
}

type prunedParentDomain struct {
	longChainDomain
	consensus *prunedParentConsensus
}

func (d prunedParentDomain) Consensus() externalapi.Consensus { return d.consensus }

// TestTransactionAcceptanceOfABlockWithAPrunedSelectedParent pins the search for the transaction of a
// block whose selected parent chain meets the virtual's only at the virtual genesis: it goes up from
// the pruning point, an acceptance found there is the answer, and anything else is inconclusive,
// because the merging chain block may be at or below the pruning point by now.
func TestTransactionAcceptanceOfABlockWithAPrunedSelectedParent(t *testing.T) {
	const pruningPoint = 40
	transaction := &externalapi.DomainTransaction{Payload: []byte("anticone")}
	containingBlock := externalapi.NewDomainHashFromByteArray(&[externalapi.DomainHashSize]byte{0xaa})

	tests := []struct {
		name             string
		mergedAt         int
		acceptedThen     bool
		pruningPointErr  error
		wantAccepting    int // index of the reported chain block, -1 for none
		wantInconclusive bool
	}{
		{name: "accepted above the pruning point", mergedAt: pruningPoint + 2, acceptedThen: true, wantAccepting: pruningPoint + 2},
		{name: "accepted at the pruning point", mergedAt: pruningPoint, acceptedThen: true, wantAccepting: -1, wantInconclusive: true},
		{name: "rejected above the pruning point", mergedAt: pruningPoint + 2, wantAccepting: -1, wantInconclusive: true},
		{name: "not merged above the pruning point", mergedAt: -1, wantAccepting: -1, wantInconclusive: true},
		{name: "pruning point unreadable", mergedAt: pruningPoint + 2, acceptedThen: true, pruningPointErr: errors.New("unreadable"),
			wantAccepting: -1, wantInconclusive: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fakeConsensus := &prunedParentConsensus{
				verdictConsensus: &verdictConsensus{longChainConsensus: newLongChainConsensus(100),
					transaction: transaction, mergedAt: test.mergedAt, acceptedThen: test.acceptedThen},
				containingBlock: containingBlock,
				pruningPoint:    pruningPoint,
				pruningPointErr: test.pruningPointErr,
			}
			context := &rpccontext.Context{Config: config.DefaultConfig(), Domain: prunedParentDomain{consensus: fakeConsensus}}

			acceptance, err := findTransactionAcceptance(context, containingBlock, consensushashing.TransactionID(transaction))
			if err != nil {
				t.Fatalf("findTransactionAcceptance: %+v", err)
			}
			var wantAccepting *externalapi.DomainHash
			if test.wantAccepting >= 0 {
				wantAccepting = fakeConsensus.chain[test.wantAccepting]
			}
			gotAcceptingOK := (acceptance.acceptingBlock == nil && wantAccepting == nil) ||
				(acceptance.acceptingBlock != nil && acceptance.acceptingBlock.Equal(wantAccepting))
			if !gotAcceptingOK || acceptance.accepted != (wantAccepting != nil) || acceptance.inconclusive != test.wantInconclusive {
				t.Fatalf("got accepting block %v, accepted %t, inconclusive %t; want block %v, inconclusive %t",
					acceptance.acceptingBlock, acceptance.accepted, acceptance.inconclusive, wantAccepting, test.wantInconclusive)
			}
		})
	}
}

// unreadableConsensus is verdictConsensus with a chain, or one chain block's acceptance data, that cannot be read.
type unreadableConsensus struct {
	*verdictConsensus
	pathErr  error
	unreadAt int
}

func (c *unreadableConsensus) GetVirtualSelectedParentChainFromBlockWithLimit(blockHash *externalapi.DomainHash,
	maxAdded, maxRemoved uint64,
) (*externalapi.SelectedChainPath, error) {
	if c.pathErr != nil {
		return nil, c.pathErr
	}
	return c.verdictConsensus.GetVirtualSelectedParentChainFromBlockWithLimit(blockHash, maxAdded, maxRemoved)
}

func (c *unreadableConsensus) GetBlockAcceptanceData(blockHash *externalapi.DomainHash) (externalapi.AcceptanceData, error) {
	if c.unreadAt >= 0 && blockHash.Equal(c.chain[c.unreadAt]) {
		return nil, errors.New("unreadable")
	}
	return c.verdictConsensus.GetBlockAcceptanceData(blockHash)
}

type unreadableDomain struct {
	longChainDomain
	consensus *unreadableConsensus
}

func (d unreadableDomain) Consensus() externalapi.Consensus { return d.consensus }

// TestTransactionAcceptanceWithAnUnreadableChain pins that a search which could not read the chain, or a
// part of it, reports only an acceptance it found: neither "not merged" nor "rejected" follows from a
// chain that was not wholly read.
func TestTransactionAcceptanceWithAnUnreadableChain(t *testing.T) {
	transaction := &externalapi.DomainTransaction{Payload: []byte("unreadable")}

	tests := []struct {
		name               string
		pathErr            error
		unreadAt, mergedAt int // indexes of chain blocks, -1 for none
		acceptedThen       bool
		wantAccepting      int // index of the reported chain block, -1 for none
		wantInconclusive   bool
	}{
		{name: "chain unreadable", pathErr: errors.New("unreadable"), unreadAt: -1, mergedAt: 5, acceptedThen: true,
			wantAccepting: -1, wantInconclusive: true},
		{name: "accepting block unreadable", unreadAt: 5, mergedAt: 5, acceptedThen: true,
			wantAccepting: -1, wantInconclusive: true},
		{name: "accepted above an unreadable block", unreadAt: 3, mergedAt: 5, acceptedThen: true, wantAccepting: 5},
		{name: "rejected above an unreadable block", unreadAt: 3, mergedAt: 5, wantAccepting: -1, wantInconclusive: true},
		{name: "rejected below an unreadable block", unreadAt: 5, mergedAt: 3, wantAccepting: -1, wantInconclusive: true},
		{name: "all read, not merged", unreadAt: -1, mergedAt: -1, wantAccepting: -1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fakeConsensus := &unreadableConsensus{
				verdictConsensus: &verdictConsensus{longChainConsensus: newLongChainConsensus(10),
					transaction: transaction, mergedAt: test.mergedAt, acceptedThen: test.acceptedThen},
				pathErr:  test.pathErr,
				unreadAt: test.unreadAt,
			}
			context := &rpccontext.Context{Config: config.DefaultConfig(), Domain: unreadableDomain{consensus: fakeConsensus}}

			acceptance, err := findTransactionAcceptance(context, &externalapi.DomainHash{}, consensushashing.TransactionID(transaction))
			if err != nil {
				t.Fatalf("findTransactionAcceptance: %+v", err)
			}
			var wantAccepting *externalapi.DomainHash
			if test.wantAccepting >= 0 {
				wantAccepting = fakeConsensus.chain[test.wantAccepting]
			}
			gotAcceptingOK := (acceptance.acceptingBlock == nil && wantAccepting == nil) ||
				(acceptance.acceptingBlock != nil && acceptance.acceptingBlock.Equal(wantAccepting))
			if !gotAcceptingOK || acceptance.accepted != (wantAccepting != nil) || acceptance.inconclusive != test.wantInconclusive {
				t.Fatalf("got accepting block %v, accepted %t, inconclusive %t; want block %v, inconclusive %t",
					acceptance.acceptingBlock, acceptance.accepted, acceptance.inconclusive, wantAccepting, test.wantInconclusive)
			}
		})
	}
}
