package rpchandlers

import (
	"testing"

	"github.com/HoosatNetwork/HTND/v2/app/rpc/rpccontext"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
)

// pathCountingConsensus holds no acceptance data and records how many chain blocks it handed out.
type pathCountingConsensus struct {
	*longChainConsensus
	handedOut int
}

func (c *pathCountingConsensus) GetVirtualSelectedParentChainFromBlock(blockHash *externalapi.DomainHash,
) (*externalapi.SelectedChainPath, error) {
	path, err := c.longChainConsensus.GetVirtualSelectedParentChainFromBlock(blockHash)
	c.handedOut += len(path.Added)
	return path, err
}

func (c *pathCountingConsensus) GetVirtualSelectedParentChainFromBlockWithLimit(blockHash *externalapi.DomainHash,
	maxAdded, maxRemoved uint64,
) (*externalapi.SelectedChainPath, error) {
	path, err := c.longChainConsensus.GetVirtualSelectedParentChainFromBlockWithLimit(blockHash, maxAdded, maxRemoved)
	c.handedOut += len(path.Added)
	return path, err
}

func (c *pathCountingConsensus) GetBlockAcceptanceData(*externalapi.DomainHash) (externalapi.AcceptanceData, error) {
	return nil, nil
}

type pathCountingDomain struct {
	longChainDomain
	consensus *pathCountingConsensus
}

func (d pathCountingDomain) Consensus() externalapi.Consensus { return d.consensus }

// TestTransactionAcceptanceReadsOnlyTheChainItSearches pins that looking for the block that accepted a
// transaction reads no more of the selected parent chain than it searches, and that it still tells a
// search that ran out of room from a chain that ended.
func TestTransactionAcceptanceReadsOnlyTheChainItSearches(t *testing.T) {
	tests := []struct {
		chainLength, handedOut int
		inconclusive           bool
	}{
		{chainLength: 10, handedOut: 10, inconclusive: false},
		{chainLength: maxChainBlocksSearchedForAcceptance, handedOut: maxChainBlocksSearchedForAcceptance, inconclusive: false},
		{chainLength: 2 * maxChainBlocksSearchedForAcceptance, handedOut: maxChainBlocksSearchedForAcceptance + 1, inconclusive: true},
	}
	for _, test := range tests {
		fakeConsensus := &pathCountingConsensus{longChainConsensus: newLongChainConsensus(test.chainLength)}
		context := &rpccontext.Context{Config: config.DefaultConfig(), Domain: pathCountingDomain{consensus: fakeConsensus}}
		acceptance, err := findTransactionAcceptance(context, &externalapi.DomainHash{}, &externalapi.DomainTransactionID{})
		if err != nil {
			t.Fatalf("findTransactionAcceptance: %+v", err)
		}
		if acceptance.inconclusive != test.inconclusive || acceptance.acceptingBlock != nil {
			t.Errorf("chain of %d blocks: got %+v, want inconclusive = %t", test.chainLength, acceptance, test.inconclusive)
		}
		if fakeConsensus.handedOut != test.handedOut {
			t.Errorf("chain of %d blocks: read %d of them, want %d", test.chainLength, fakeConsensus.handedOut, test.handedOut)
		}
	}
}
