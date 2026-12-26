package consensusstatemanager

import (
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/database"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
)

func (csm *consensusStateManager) GetVirtualSelectedParentChainFromBlock(stagingArea *model.StagingArea, blockHash *externalapi.DomainHash) (*externalapi.SelectedChainPath, error) {
	// Calculate chain changes between the given blockHash and the
	// virtual's selected parent. Note that we explicitly don't
	// do the calculation against the virtual itself so that we
	// won't later need to remove it from the result.
	virtualGHOSTDAGData, err := csm.ghostdagDataStore.Get(csm.databaseContext, stagingArea, model.VirtualBlockHash, false)
	if database.IsNotFoundError(err) {
		log.Infof("GetVirtualSelectedParentChainFromBlock failed to retrieve with %s\n", model.VirtualBlockHash)
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	virtualSelectedParent := virtualGHOSTDAGData.SelectedParent()

	return csm.dagTraversalManager.CalculateChainPath(stagingArea, blockHash, virtualSelectedParent)
}

// GetVirtualSelectedParentChainFromBlockWithLimit is GetVirtualSelectedParentChainFromBlock
// with at most maxAdded added chain blocks, the lowest ones. A blockHash more than maxRemoved blocks
// off the selected parent chain is an error. For both limits 0 means no limit.
func (csm *consensusStateManager) GetVirtualSelectedParentChainFromBlockWithLimit(stagingArea *model.StagingArea,
	blockHash *externalapi.DomainHash, maxAdded, maxRemoved uint64,
) (*externalapi.SelectedChainPath, error) {
	virtualGHOSTDAGData, err := csm.ghostdagDataStore.Get(csm.databaseContext, stagingArea, model.VirtualBlockHash, false)
	if err != nil {
		return nil, err
	}
	virtualSelectedParent := virtualGHOSTDAGData.SelectedParent()

	return csm.dagTraversalManager.CalculateChainPathWithLimit(stagingArea, blockHash, virtualSelectedParent, maxAdded, maxRemoved)
}
