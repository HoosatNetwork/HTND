package dagtraversalmanager

import (
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/db/database"
	"github.com/pkg/errors"
)

// dagTraversalManager exposes methods for traversing blocks
// in the DAG
type dagTraversalManager struct {
	databaseContext model.DBReader

	dagTopologyManager             model.DAGTopologyManager
	ghostdagManager                model.GHOSTDAGManager
	ghostdagDataStore              model.GHOSTDAGDataStore
	reachabilityManager            model.ReachabilityManager
	daaWindowStore                 model.BlocksWithTrustedDataDAAWindowStore
	genesisHash                    *externalapi.DomainHash
	difficultyAdjustmentWindowSize []int
	windowHeapSliceStore           model.WindowHeapSliceStore
	// daaBlocksStore and powScores select the window size of a block's own version (see DAABlockWindow).
	daaBlocksStore model.DAABlocksStore
	powScores      []uint64
}

// New instantiates a new DAGTraversalManager
func New(
	databaseContext model.DBReader,
	dagTopologyManager model.DAGTopologyManager,
	ghostdagDataStore model.GHOSTDAGDataStore,
	reachabilityManager model.ReachabilityManager,
	ghostdagManager model.GHOSTDAGManager,
	daaWindowStore model.BlocksWithTrustedDataDAAWindowStore,
	windowHeapSliceStore model.WindowHeapSliceStore,
	genesisHash *externalapi.DomainHash,
	difficultyAdjustmentWindowSize []int,
	daaBlocksStore model.DAABlocksStore,
	powScores []uint64,
) model.DAGTraversalManager {
	return &dagTraversalManager{
		databaseContext:     databaseContext,
		dagTopologyManager:  dagTopologyManager,
		ghostdagDataStore:   ghostdagDataStore,
		reachabilityManager: reachabilityManager,
		ghostdagManager:     ghostdagManager,
		daaWindowStore:      daaWindowStore,

		genesisHash:                    genesisHash,
		difficultyAdjustmentWindowSize: difficultyAdjustmentWindowSize,
		windowHeapSliceStore:           windowHeapSliceStore,
		daaBlocksStore:                 daaBlocksStore,
		powScores:                      powScores,
	}
}

func (dtm *dagTraversalManager) LowestChainBlockAboveOrEqualToBlueScore(stagingArea *model.StagingArea, highHash *externalapi.DomainHash, blueScore uint64) (*externalapi.DomainHash, error) {
	highBlockGHOSTDAGData, err := dtm.ghostdagDataStore.Get(dtm.databaseContext, stagingArea, highHash, false)
	if database.IsNotFoundError(err) {
		log.Infof("LowestChainBlockAboveOrEqualToBlueScore failed to retrieve with %s\n", highHash)
		return nil, err
	}
	if err != nil {
		return nil, err
	}

	if highBlockGHOSTDAGData.BlueScore() < blueScore {
		return nil, errors.Errorf("the given blue score %d is higher than block %s blue score of %d",
			blueScore, highHash, highBlockGHOSTDAGData.BlueScore())
	}

	currentHash := highHash
	currentBlockGHOSTDAGData := highBlockGHOSTDAGData

	for !currentHash.Equal(dtm.genesisHash) {
		selectedParentBlockGHOSTDAGData, err := dtm.ghostdagDataStore.Get(dtm.databaseContext, stagingArea,
			currentBlockGHOSTDAGData.SelectedParent(), false)
		if err != nil {
			return nil, err
		}

		if selectedParentBlockGHOSTDAGData.BlueScore() < blueScore {
			break
		}
		currentHash = currentBlockGHOSTDAGData.SelectedParent()
		currentBlockGHOSTDAGData = selectedParentBlockGHOSTDAGData
	}

	return currentHash, nil
}

func (dtm *dagTraversalManager) CalculateChainPath(stagingArea *model.StagingArea,
	fromBlockHash, toBlockHash *externalapi.DomainHash,
) (*externalapi.SelectedChainPath, error) {
	// Walk down from fromBlockHash until we reach the common selected
	// parent chain ancestor of fromBlockHash and toBlockHash. Note
	// that this slice will be empty if fromBlockHash is the selected
	// parent of toBlockHash
	var removed []*externalapi.DomainHash
	current := fromBlockHash
	for {
		isCurrentInTheSelectedParentChainOfNewVirtualSelectedParent, err := dtm.dagTopologyManager.IsInSelectedParentChainOf(stagingArea, current, toBlockHash)
		if err != nil {
			return nil, err
		}
		if isCurrentInTheSelectedParentChainOfNewVirtualSelectedParent {
			break
		}
		removed = append(removed, current)

		currentGHOSTDAGData, err := dtm.ghostdagDataStore.Get(dtm.databaseContext, stagingArea, current, false)
		if database.IsNotFoundError(err) {
			log.Infof("CalculateChainPath failed to retrieve with %s\n", current)
			return nil, err
		}
		if err != nil {
			return nil, err
		}
		current = currentGHOSTDAGData.SelectedParent()
	}
	commonAncestor := current

	// Walk down from the toBlockHash to the common ancestor
	var added []*externalapi.DomainHash
	current = toBlockHash
	for !current.Equal(commonAncestor) {
		added = append(added, current)
		currentGHOSTDAGData, err := dtm.ghostdagDataStore.Get(dtm.databaseContext, stagingArea, current, false)
		if err != nil {
			return nil, err
		}
		current = currentGHOSTDAGData.SelectedParent()
	}

	// Reverse the order of `added` so that it's sorted from low hash to high hash
	for i, j := 0, len(added)-1; i < j; i, j = i+1, j-1 {
		added[i], added[j] = added[j], added[i]
	}

	return &externalapi.SelectedChainPath{
		Added:   added,
		Removed: removed,
	}, nil
}

// CalculateChainPathWithLimit is CalculateChainPath with at most maxAdded added chain
// blocks, the lowest ones. CalculateChainPath walks down from toBlockHash to the common
// ancestor, which takes as long as that whole chain is; this one walks up from the common
// ancestor instead, so its cost depends on maxAdded and not on the distance to toBlockHash.
// When fromBlockHash is more than maxRemoved blocks off the selected parent chain of toBlockHash,
// it returns an error. For both limits 0 means no limit.
func (dtm *dagTraversalManager) CalculateChainPathWithLimit(stagingArea *model.StagingArea,
	fromBlockHash, toBlockHash *externalapi.DomainHash, maxAdded, maxRemoved uint64,
) (*externalapi.SelectedChainPath, error) {
	if maxAdded == 0 && maxRemoved == 0 {
		return dtm.CalculateChainPath(stagingArea, fromBlockHash, toBlockHash)
	}

	// Walk down from fromBlockHash until we reach the common selected
	// parent chain ancestor of fromBlockHash and toBlockHash.
	var removed []*externalapi.DomainHash
	current := fromBlockHash
	for {
		isInSelectedParentChain, err := dtm.dagTopologyManager.IsInSelectedParentChainOf(stagingArea, current, toBlockHash)
		if err != nil {
			return nil, err
		}
		if isInSelectedParentChain {
			break
		}
		if maxRemoved != 0 && uint64(len(removed)) >= maxRemoved {
			return nil, errors.Errorf("block %s is more than %d blocks off the selected parent chain, start from a block on it",
				fromBlockHash, maxRemoved)
		}
		removed = append(removed, current)

		currentGHOSTDAGData, err := dtm.ghostdagDataStore.Get(dtm.databaseContext, stagingArea, current, false)
		if err != nil {
			return nil, err
		}
		current = currentGHOSTDAGData.SelectedParent()
	}

	// The virtual genesis is the root of the reachability tree, so it is on every selected parent
	// chain, but it is not a block. A walk up from it goes through the reachability tree, which on a
	// node synced from a pruning proof holds headers of higher proof levels, not consecutive chain
	// blocks. Rusty-kaspa refuses a start whose selected parent chain does not hold its retention root
	// (consensus/src/consensus/mod.rs, get_virtual_chain_from_block).
	if current.Equal(model.VirtualGenesisBlockHash) {
		return nil, errors.Wrapf(model.ErrChainMeetsAtVirtualGenesis, "block %s", fromBlockHash)
	}

	// Walk up from the common ancestor towards toBlockHash, one chain block at a time
	var added []*externalapi.DomainHash
	for (maxAdded == 0 || uint64(len(added)) < maxAdded) && !current.Equal(toBlockHash) {
		child, err := dtm.dagTopologyManager.ChildInSelectedParentChainOf(stagingArea, current, toBlockHash)
		if err != nil {
			return nil, err
		}
		added = append(added, child)
		current = child
	}

	return &externalapi.SelectedChainPath{
		Added:   added,
		Removed: removed,
	}, nil
}
