package rpchandlers

import (
	"strings"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/app/appmessage"
	"github.com/HoosatNetwork/HTND/v2/app/rpc/rpccontext"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/testutils"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/config"
	"github.com/pkg/errors"
)

// TestVirtualSelectedParentChainRefusesTheVirtualGenesis pins that the virtual genesis, which
// consensus stages as a valid block status but which is not a block, is refused as a start hash,
// while a real block still is a start, and that consensus refuses a walk that would start from it.
func TestVirtualSelectedParentChainRefusesTheVirtualGenesis(t *testing.T) {
	testutils.ForAllNets(t, true, func(t *testing.T, consensusConfig *consensus.Config) {
		tc, teardown, err := consensus.NewFactory().NewTestConsensus(consensusConfig, "TestVSPCVirtualGenesis")
		if err != nil {
			t.Fatalf("NewTestConsensus: %+v", err)
		}
		defer teardown(false)

		if _, _, err := tc.AddBlock([]*externalapi.DomainHash{consensusConfig.GenesisHash}, nil, nil); err != nil {
			t.Fatalf("AddBlock: %+v", err)
		}

		cfg := config.DefaultConfig()
		cfg.ActiveNetParams = &consensusConfig.Params
		ctx := &rpccontext.Context{Config: cfg, Domain: truncatedTestDomain{consensus: tc}}

		request := appmessage.NewGetVirtualSelectedParentChainFromBlockRequestMessage(
			model.VirtualGenesisBlockHash.String(), false)
		raw, err := HandleGetVirtualSelectedParentChainFromBlock(ctx, nil, request)
		if err != nil {
			t.Fatalf("HandleGetVirtualSelectedParentChainFromBlock: %+v", err)
		}
		response := raw.(*appmessage.GetVirtualSelectedParentChainFromBlockResponseMessage)
		if response.Error == nil || !strings.Contains(response.Error.Message, "is not a block") {
			t.Fatalf("virtual genesis as start: got error %v and %d added chain blocks, want a refusal",
				response.Error, len(response.AddedChainBlockHashes))
		}
		if len(response.AddedChainBlockHashes) != 0 || response.Truncated {
			t.Fatalf("refusal carries %d added chain blocks, truncated = %t",
				len(response.AddedChainBlockHashes), response.Truncated)
		}

		fromGenesis := callVSPCResponse(t, ctx, consensusConfig.GenesisHash.String(), false, 0)
		if len(fromGenesis.AddedChainBlockHashes) != 1 {
			t.Fatalf("genesis as start: got %d added chain blocks, want 1", len(fromGenesis.AddedChainBlockHashes))
		}

		// Consensus refuses a walk whose start meets the selected parent chain only at the virtual
		// genesis, which is also where the chain of a block whose selected parent was pruned ends.
		if _, err := tc.GetVirtualSelectedParentChainFromBlockWithLimit(model.VirtualGenesisBlockHash, 10, 10); !errors.Is(err,
			model.ErrChainMeetsAtVirtualGenesis) {
			t.Fatalf("consensus walk from the virtual genesis: got %v, want ErrChainMeetsAtVirtualGenesis", err)
		}
		if path, err := tc.GetVirtualSelectedParentChainFromBlockWithLimit(consensusConfig.GenesisHash, 10, 10); err != nil ||
			len(path.Added) != 1 {
			t.Fatalf("consensus walk from genesis: got %v, %v, want 1 added chain block", path, err)
		}
	})
}
