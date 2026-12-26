package rpchandlers

import (
	"testing"

	"github.com/HoosatNetwork/HTND/v2/app/appmessage"
	"github.com/HoosatNetwork/HTND/v2/app/rpc/rpccontext"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
)

// TestMaxAddedChainBlocksIsTheSmallerOfRequestAndNode pins that a request can lower the node's maximum
// but not raise it, that 0 means no limit on either side, and that the node's maximum alone bounds how far
// a start block may be off the selected parent chain.
func TestMaxAddedChainBlocksIsTheSmallerOfRequestAndNode(t *testing.T) {
	const chainLength = 50
	tests := []struct {
		requested, nodeMaximum uint64
		want                   int
	}{
		{requested: 0, nodeMaximum: 0, want: chainLength},
		{requested: 0, nodeMaximum: 20, want: 20},
		{requested: 7, nodeMaximum: 0, want: 7},
		{requested: 7, nodeMaximum: 20, want: 7},
		{requested: 30, nodeMaximum: 20, want: 20},
		{requested: 20, nodeMaximum: 20, want: 20},
		{requested: 100, nodeMaximum: 0, want: chainLength},
		{requested: 100, nodeMaximum: 100, want: chainLength},
	}
	for _, test := range tests {
		cfg := config.DefaultConfig()
		cfg.RPCMaxChainBlocks = test.nodeMaximum
		fakeConsensus := newLongChainConsensus(chainLength)
		context := &rpccontext.Context{Config: cfg, Domain: longChainDomain{consensus: fakeConsensus}}

		request := appmessage.NewGetVirtualSelectedParentChainFromBlockRequestMessage(
			(&externalapi.DomainHash{}).String(), false)
		request.MaxAddedChainBlocks = test.requested
		if got := len(addedChainBlocks(t, context, request)); got != test.want {
			t.Errorf("requested %d, node maximum %d: got %d added chain blocks, want %d",
				test.requested, test.nodeMaximum, got, test.want)
		}
		if fakeConsensus.maxRemoved != test.nodeMaximum {
			t.Errorf("requested %d, node maximum %d: got the limit %d for removed chain blocks, want %d",
				test.requested, test.nodeMaximum, fakeConsensus.maxRemoved, test.nodeMaximum)
		}
	}
}
