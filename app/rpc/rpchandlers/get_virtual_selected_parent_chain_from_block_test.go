package rpchandlers

import (
	"encoding/binary"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/app/appmessage"
	"github.com/HoosatNetwork/HTND/v2/app/rpc/rpccontext"
	"github.com/HoosatNetwork/HTND/v2/domain"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
)

// longChainConsensus has a selected parent chain of chainLength blocks over the start hash.
type longChainConsensus struct {
	externalapi.Consensus
	chain []*externalapi.DomainHash

	// maxRemoved is the limit of the last call
	maxRemoved uint64
}

func newLongChainConsensus(chainLength int) *longChainConsensus {
	chain := make([]*externalapi.DomainHash, chainLength)
	for i := range chain {
		var hash [externalapi.DomainHashSize]byte
		binary.BigEndian.PutUint64(hash[:], uint64(i+1))
		chain[i] = externalapi.NewDomainHashFromByteArray(&hash)
	}
	return &longChainConsensus{chain: chain}
}

func (c *longChainConsensus) above(blockHash *externalapi.DomainHash) []*externalapi.DomainHash {
	for i, hash := range c.chain {
		if hash.Equal(blockHash) {
			return c.chain[i+1:]
		}
	}
	return c.chain
}

func (c *longChainConsensus) GetVirtualSelectedParentChainFromBlock(blockHash *externalapi.DomainHash,
) (*externalapi.SelectedChainPath, error) {
	return &externalapi.SelectedChainPath{Added: c.above(blockHash)}, nil
}

func (c *longChainConsensus) GetVirtualSelectedParentChainFromBlockWithLimit(blockHash *externalapi.DomainHash,
	maxAdded, maxRemoved uint64,
) (*externalapi.SelectedChainPath, error) {
	c.maxRemoved = maxRemoved
	added := c.above(blockHash)
	if maxAdded != 0 && uint64(len(added)) > maxAdded {
		added = added[:maxAdded]
	}
	return &externalapi.SelectedChainPath{Added: added}, nil
}

type longChainDomain struct {
	domain.Domain
	consensus *longChainConsensus
}

func (d longChainDomain) Consensus() externalapi.Consensus { return d.consensus }

func addedChainBlocks(t *testing.T, context *rpccontext.Context,
	request *appmessage.GetVirtualSelectedParentChainFromBlockRequestMessage,
) []string {
	t.Helper()
	response, err := HandleGetVirtualSelectedParentChainFromBlock(context, nil, request)
	if err != nil {
		t.Fatalf("HandleGetVirtualSelectedParentChainFromBlock: %+v", err)
	}
	chainResponse := response.(*appmessage.GetVirtualSelectedParentChainFromBlockResponseMessage)
	if chainResponse.Error != nil {
		t.Fatalf("HandleGetVirtualSelectedParentChainFromBlock: %s", chainResponse.Error.Message)
	}
	return chainResponse.AddedChainBlockHashes
}

// TestVirtualSelectedParentChainIsReadInBoundedResponses pins that with the default configuration a
// request that names no limit gets a bounded number of chain blocks, and that a client which goes on
// from the last one it got reads the whole chain without a gap.
func TestVirtualSelectedParentChainIsReadInBoundedResponses(t *testing.T) {
	const defaultMaximum = 10_000
	fakeConsensus := newLongChainConsensus(2*defaultMaximum + 5)
	context := &rpccontext.Context{Config: config.DefaultConfig(), Domain: longChainDomain{consensus: fakeConsensus}}

	var read []string
	startHash := (&externalapi.DomainHash{}).String()
	for {
		added := addedChainBlocks(t, context,
			appmessage.NewGetVirtualSelectedParentChainFromBlockRequestMessage(startHash, false))
		if len(added) > defaultMaximum {
			t.Fatalf("got %d added chain blocks in one response, want at most %d", len(added), defaultMaximum)
		}
		if len(added) == 0 {
			break
		}
		read = append(read, added...)
		startHash = added[len(added)-1]
	}

	if len(read) != len(fakeConsensus.chain) {
		t.Fatalf("read %d chain blocks, want %d", len(read), len(fakeConsensus.chain))
	}
	for i, hash := range fakeConsensus.chain {
		if read[i] != hash.String() {
			t.Fatalf("chain block %d: got %s, want %s", i, read[i], hash)
		}
	}
}
