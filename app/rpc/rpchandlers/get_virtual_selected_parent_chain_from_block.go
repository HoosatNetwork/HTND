package rpchandlers

import (
	"math"

	"github.com/HoosatNetwork/HTND/v2/app/appmessage"
	"github.com/HoosatNetwork/HTND/v2/app/rpc/rpccontext"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/database"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/network/netadapter/router"
	"github.com/pkg/errors"
)

// HandleGetVirtualSelectedParentChainFromBlock handles the respectively named RPC command
func HandleGetVirtualSelectedParentChainFromBlock(context *rpccontext.Context, _ *router.Router, request appmessage.Message) (appmessage.Message, error) {
	getVirtualSelectedParentChainFromBlockRequest := request.(*appmessage.GetVirtualSelectedParentChainFromBlockRequestMessage)

	startHash, err := externalapi.NewDomainHashFromString(getVirtualSelectedParentChainFromBlockRequest.StartHash)
	if err != nil {
		errorMessage := &appmessage.GetVirtualSelectedParentChainFromBlockResponseMessage{}
		errorMessage.Error = appmessage.RPCErrorf("Could not parse startHash: %s", err)
		return errorMessage, nil
	}

	// The virtual genesis is the root of the reachability tree, not a block. Consensus stages it as
	// valid, so it would pass as a start, and a walk up from it goes through the reachability tree,
	// which on a node synced from a pruning proof also holds headers of higher proof levels.
	if startHash.Equal(model.VirtualGenesisBlockHash) {
		errorMessage := &appmessage.GetVirtualSelectedParentChainFromBlockResponseMessage{}
		errorMessage.Error = appmessage.RPCErrorf("startHash %s is not a block", startHash)
		return errorMessage, nil
	}

	limit := maxAddedChainBlocks(getVirtualSelectedParentChainFromBlockRequest.MaxAddedChainBlocks,
		context.Config.RPCMaxChainBlocks)
	queryLimit := limit
	if limit > 0 && limit < math.MaxUint64 {
		queryLimit = limit + 1
	}

	virtualSelectedParentChain, err := context.Domain.Consensus().GetVirtualSelectedParentChainFromBlockWithLimit(
		startHash, queryLimit, context.Config.RPCMaxChainBlocks)
	if err != nil {
		response := &appmessage.GetVirtualSelectedParentChainFromBlockResponseMessage{}
		response.Error = appmessage.RPCErrorf("Could not build virtual "+
			"selected parent chain from %s: %s", getVirtualSelectedParentChainFromBlockRequest.StartHash, err)
		return response, nil
	}

	truncated := limit > 0 && uint64(len(virtualSelectedParentChain.Added)) > limit
	if truncated {
		virtualSelectedParentChain = &externalapi.SelectedChainPath{
			Added:   virtualSelectedParentChain.Added[:limit],
			Removed: virtualSelectedParentChain.Removed,
		}
	}

	chainChangedNotification, err := context.ConvertVirtualSelectedParentChainChangesToChainChangedNotificationMessage(virtualSelectedParentChain, getVirtualSelectedParentChainFromBlockRequest.IncludeAcceptedTransactionIDs)
	if err != nil {
		// Initialize default empty values for the response to avoid nil pointer dereference
		removedChainBlockHashes := []string{}
		addedChainBlockHashes := []string{}
		acceptedTransactionIDs := []*appmessage.AcceptedTransactionIDs{}

		// If chainChangedNotification is not nil, use its values
		if chainChangedNotification != nil {
			if chainChangedNotification.RemovedChainBlockHashes != nil {
				removedChainBlockHashes = chainChangedNotification.RemovedChainBlockHashes
			}
			if chainChangedNotification.AddedChainBlockHashes != nil {
				addedChainBlockHashes = chainChangedNotification.AddedChainBlockHashes
			}
			if chainChangedNotification.AcceptedTransactionIDs != nil {
				acceptedTransactionIDs = chainChangedNotification.AcceptedTransactionIDs
			}
		}

		response := appmessage.NewGetVirtualSelectedParentChainFromBlockResponseMessage(
			removedChainBlockHashes,
			addedChainBlockHashes,
			acceptedTransactionIDs,
		)
		if errors.Is(err, database.ErrNotFound) {
			response.Error = appmessage.RPCErrorf("Acceptance data not found for one or more blocks in the chain starting from %s", getVirtualSelectedParentChainFromBlockRequest.StartHash)
			return response, nil
		}
		return nil, err
	}
	response := appmessage.NewGetVirtualSelectedParentChainFromBlockResponseMessage(
		chainChangedNotification.RemovedChainBlockHashes, chainChangedNotification.AddedChainBlockHashes,
		chainChangedNotification.AcceptedTransactionIDs)
	response.Truncated = truncated
	return response, nil
}

// maxAddedChainBlocks returns the number of added chain blocks to answer with: the smaller of what the
// request asks for and what the node allows. 0 means no limit in both, and in the result.
func maxAddedChainBlocks(requested, nodeMaximum uint64) uint64 {
	if requested == 0 {
		return nodeMaximum
	}
	if nodeMaximum == 0 {
		return requested
	}
	return min(requested, nodeMaximum)
}
