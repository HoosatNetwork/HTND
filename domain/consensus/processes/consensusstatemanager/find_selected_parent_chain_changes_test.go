package consensusstatemanager_test

import (
	"testing"

	"github.com/HoosatNetwork/HTND/v2/domain/consensus"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/testutils"
)

func TestCalculateChainPath(t *testing.T) {
	testutils.ForAllNets(t, true, func(t *testing.T, consensusConfig *consensus.Config) {
		factory := consensus.NewFactory()
		consensus, teardown, err := factory.NewTestConsensus(consensusConfig, "TestCalculateChainPath")
		if err != nil {
			t.Fatalf("Error setting up consensus: %+v", err)
		}
		defer teardown(false)

		// Add block A over the genesis
		blockAHash, blockAVirtualChangeSet, err := consensus.AddBlock([]*externalapi.DomainHash{consensusConfig.GenesisHash}, nil, nil)
		if err != nil {
			t.Fatalf("Error adding block A: %+v", err)
		}
		blockASelectedParentChainChanges := blockAVirtualChangeSet.VirtualSelectedParentChainChanges

		// Make sure that the removed slice is empty
		if len(blockASelectedParentChainChanges.Removed) > 0 {
			t.Fatalf("The `removed` slice is not empty after inserting block A")
		}

		// Make sure that the added slice contains only blockAHash
		if len(blockASelectedParentChainChanges.Added) != 1 {
			t.Fatalf("The `added` slice contains an unexpected amount of items after inserting block A. "+
				"Want: %d, got: %d", 1, len(blockASelectedParentChainChanges.Added))
		}
		if !blockASelectedParentChainChanges.Added[0].Equal(blockAHash) {
			t.Fatalf("The `added` slice contains an unexpected hash. Want: %s, got: %s",
				blockAHash, blockASelectedParentChainChanges.Added[0])
		}

		// Add block B over the genesis
		blockBHash, _, err := consensus.AddBlock([]*externalapi.DomainHash{consensusConfig.GenesisHash}, nil, nil)
		if err != nil {
			t.Fatalf("Error adding block B: %+v", err)
		}

		// Figure out which among blocks A and B is NOT the virtual selected parent
		virtualGHOSTDAGData, err := consensus.GHOSTDAGDataStore().Get(consensus.DatabaseContext(), model.NewStagingArea(), model.VirtualBlockHash, false)
		if err != nil {
			t.Fatalf("Error getting virtual GHOSTDAG data: %+v", err)
		}
		virtualSelectedParent := virtualGHOSTDAGData.SelectedParent()
		notVirtualSelectedParent := blockAHash
		if virtualSelectedParent.Equal(blockAHash) {
			notVirtualSelectedParent = blockBHash
		}

		// Add block C over the block that isn't the current virtual's selected parent
		// We expect this to cause a reorg
		blockCHash, blockCVirtualChangeSet, err := consensus.AddBlock([]*externalapi.DomainHash{notVirtualSelectedParent}, nil, nil)
		if err != nil {
			t.Fatalf("Error adding block C: %+v", err)
		}
		blockCSelectedParentChainChanges := blockCVirtualChangeSet.VirtualSelectedParentChainChanges

		// Make sure that the removed slice contains only the block that was previously
		// the selected parent
		if len(blockCSelectedParentChainChanges.Removed) != 1 {
			t.Fatalf("The `removed` slice contains an unexpected amount of items after inserting block C. "+
				"Want: %d, got: %d", 1, len(blockCSelectedParentChainChanges.Removed))
		}
		if !blockCSelectedParentChainChanges.Removed[0].Equal(virtualSelectedParent) {
			t.Fatalf("The `removed` slice contains an unexpected hash. "+
				"Want: %s, got: %s", virtualSelectedParent, blockCSelectedParentChainChanges.Removed[0])
		}

		// Make sure that the added slice contains the block that was NOT previously
		// the selected parent and blockCHash, in that order
		if len(blockCSelectedParentChainChanges.Added) != 2 {
			t.Fatalf("The `added` slice contains an unexpected amount of items after inserting block C. "+
				"Want: %d, got: %d", 2, len(blockCSelectedParentChainChanges.Added))
		}
		if !blockCSelectedParentChainChanges.Added[0].Equal(notVirtualSelectedParent) {
			t.Fatalf("The `added` slice contains an unexpected hash as the first item. "+
				"Want: %s, got: %s", notVirtualSelectedParent, blockCSelectedParentChainChanges.Added[0])
		}
		if !blockCSelectedParentChainChanges.Added[1].Equal(blockCHash) {
			t.Fatalf("The `added` slice contains an unexpected hash as the second item. "+
				"Want: %s, got: %s", blockCHash, blockCSelectedParentChainChanges.Added[1])
		}

		// Add block D over the genesis
		_, blockDVirtualChangeSet, err := consensus.AddBlock([]*externalapi.DomainHash{consensusConfig.GenesisHash}, nil, nil)
		if err != nil {
			t.Fatalf("Error adding block D: %+v", err)
		}
		blockDSelectedParentChainChanges := blockDVirtualChangeSet.VirtualSelectedParentChainChanges

		// Make sure that both the added and the removed slices are empty
		if len(blockDSelectedParentChainChanges.Added) > 0 {
			t.Fatalf("The `added` slice is not empty after inserting block D")
		}
		if len(blockDSelectedParentChainChanges.Removed) > 0 {
			t.Fatalf("The `removed` slice is not empty after inserting block D")
		}
	})
}

func TestCalculateChainPathWithLimit(t *testing.T) {
	testutils.ForAllNets(t, true, func(t *testing.T, consensusConfig *consensus.Config) {
		factory := consensus.NewFactory()
		consensus, teardown, err := factory.NewTestConsensus(consensusConfig, "TestCalculateChainPathWithLimit")
		if err != nil {
			t.Fatalf("Error setting up consensus: %+v", err)
		}
		defer teardown(false)

		// Build a chain of 12 blocks over the genesis
		const chainLength = 12
		chain := make([]*externalapi.DomainHash, 0, chainLength)
		tip := consensusConfig.GenesisHash
		for i := 0; i < chainLength; i++ {
			tip, _, err = consensus.AddBlock([]*externalapi.DomainHash{tip}, nil, nil)
			if err != nil {
				t.Fatalf("Error adding chain block %d: %+v", i, err)
			}
			chain = append(chain, tip)
		}

		// Add a side block over the third chain block
		sideBlock, _, err := consensus.AddBlock([]*externalapi.DomainHash{chain[2]}, nil, nil)
		if err != nil {
			t.Fatalf("Error adding the side block: %+v", err)
		}

		// The whole chain, without a limit and with limit 0
		path, err := consensus.GetVirtualSelectedParentChainFromBlock(consensusConfig.GenesisHash)
		if err != nil {
			t.Fatalf("GetVirtualSelectedParentChainFromBlock: %+v", err)
		}
		if !externalapi.HashesEqual(path.Added, chain) || len(path.Removed) != 0 {
			t.Fatalf("Unexpected chain from the genesis. Want: %s, got: %s (removed %s)", chain, path.Added, path.Removed)
		}
		path, err = consensus.GetVirtualSelectedParentChainFromBlockWithLimit(consensusConfig.GenesisHash, 0, 0)
		if err != nil {
			t.Fatalf("GetVirtualSelectedParentChainFromBlockWithLimit: %+v", err)
		}
		if !externalapi.HashesEqual(path.Added, chain) || len(path.Removed) != 0 {
			t.Fatalf("Unexpected chain with limit 0. Want: %s, got: %s (removed %s)", chain, path.Added, path.Removed)
		}

		// The chain read in pieces
		for _, limit := range []uint64{1, 4, 5, chainLength, chainLength + 10} {
			var read []*externalapi.DomainHash
			from := consensusConfig.GenesisHash
			for {
				path, err := consensus.GetVirtualSelectedParentChainFromBlockWithLimit(from, limit, limit)
				if err != nil {
					t.Fatalf("GetVirtualSelectedParentChainFromBlockWithLimit, limit %d: %+v", limit, err)
				}
				if len(path.Removed) != 0 {
					t.Fatalf("Limit %d: the `removed` slice is not empty from chain block %s", limit, from)
				}
				if uint64(len(path.Added)) > limit {
					t.Fatalf("Limit %d: got %d added chain blocks", limit, len(path.Added))
				}
				read = append(read, path.Added...)
				if uint64(len(path.Added)) < limit {
					break
				}
				from = path.Added[len(path.Added)-1]
			}
			if !externalapi.HashesEqual(read, chain) {
				t.Fatalf("Limit %d: unexpected chain. Want: %s, got: %s", limit, chain, read)
			}
		}

		// From a block outside the chain: the removed block is reported with and without a limit
		path, err = consensus.GetVirtualSelectedParentChainFromBlock(sideBlock)
		if err != nil {
			t.Fatalf("GetVirtualSelectedParentChainFromBlock: %+v", err)
		}
		wantRemoved := []*externalapi.DomainHash{sideBlock}
		if !externalapi.HashesEqual(path.Removed, wantRemoved) || !externalapi.HashesEqual(path.Added, chain[3:]) {
			t.Fatalf("Unexpected path from the side block: removed %s, added %s", path.Removed, path.Added)
		}
		path, err = consensus.GetVirtualSelectedParentChainFromBlockWithLimit(sideBlock, 2, 1)
		if err != nil {
			t.Fatalf("GetVirtualSelectedParentChainFromBlockWithLimit: %+v", err)
		}
		if !externalapi.HashesEqual(path.Removed, wantRemoved) || !externalapi.HashesEqual(path.Added, chain[3:5]) {
			t.Fatalf("Unexpected path from the side block with limit 2: removed %s, added %s", path.Removed, path.Added)
		}

		// From the virtual selected parent there is nothing to add
		path, err = consensus.GetVirtualSelectedParentChainFromBlockWithLimit(tip, 2, 2)
		if err != nil {
			t.Fatalf("GetVirtualSelectedParentChainFromBlockWithLimit: %+v", err)
		}
		if len(path.Removed) != 0 || len(path.Added) != 0 {
			t.Fatalf("Unexpected path from the virtual selected parent: removed %s, added %s", path.Removed, path.Added)
		}

		// A side chain of three blocks: readable up to its length, refused when it is longer than the limit
		sideTip := sideBlock
		wantRemoved = []*externalapi.DomainHash{sideBlock}
		for i := 0; i < 2; i++ {
			sideTip, _, err = consensus.AddBlock([]*externalapi.DomainHash{sideTip}, nil, nil)
			if err != nil {
				t.Fatalf("Error adding side chain block %d: %+v", i, err)
			}
			wantRemoved = append([]*externalapi.DomainHash{sideTip}, wantRemoved...)
		}
		for _, limits := range [][2]uint64{{0, 3}, {100, 3}, {100, 0}} {
			path, err = consensus.GetVirtualSelectedParentChainFromBlockWithLimit(sideTip, limits[0], limits[1])
			if err != nil {
				t.Fatalf("GetVirtualSelectedParentChainFromBlockWithLimit, limits %d: %+v", limits, err)
			}
			if !externalapi.HashesEqual(path.Removed, wantRemoved) || !externalapi.HashesEqual(path.Added, chain[3:]) {
				t.Fatalf("Unexpected path from the side tip, limits %d: removed %s, added %s", limits, path.Removed, path.Added)
			}
		}
		for _, maxAdded := range []uint64{0, 1, 100} {
			_, err = consensus.GetVirtualSelectedParentChainFromBlockWithLimit(sideTip, maxAdded, 2)
			if err == nil {
				t.Fatalf("Expected an error from a side tip 3 blocks off the chain with maxRemoved 2, maxAdded %d", maxAdded)
			}
		}
	})
}
