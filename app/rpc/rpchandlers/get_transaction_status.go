package rpchandlers

import (
	"github.com/HoosatNetwork/HTND/v2/app/appmessage"
	"github.com/HoosatNetwork/HTND/v2/app/rpc/rpccontext"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/consensushashing"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/transactionid"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/network/netadapter/router"
	"github.com/pkg/errors"
)

// HandleGetTransactionStatus handles the respectively named RPC command.
// confirmationsConsideredSettled is where an accepted transaction is additionally reported as
// confirmed. Accepted means a chain block took it; confirmed means enough chain has been built on
// top that reversal is not a practical concern. The two used to be the wrong way round - fewer than
// 1000 confirmations reported "confirmed" and more reported "accepted" - so a transaction became
// less settled-sounding the deeper it was buried.
const confirmationsConsideredSettled = 1000

func HandleGetTransactionStatus(context *rpccontext.Context, _ *router.Router, request appmessage.Message) (appmessage.Message, error) {
	getTransactionStatusRequest := request.(*appmessage.GetTransactionStatusRequestMessage)

	transactionID, err := transactionid.FromString(getTransactionStatusRequest.TransactionID)
	if err != nil {
		// An unparseable id is a malformed request, not a transaction the node has never seen.
		// Answering "not found" told the caller something about the network when the truth was about
		// the question: a transaction id that lost a character in a copy-paste came back as NOT_FOUND,
		// indistinguishable from a transaction that genuinely had not propagated, and sent an
		// investigation after the network instead of the typo.
		response := &appmessage.GetTransactionStatusResponseMessage{
			Status: appmessage.TransactionStatusUnknown,
		}
		response.Error = appmessage.RPCErrorf(
			"%q is not a valid transaction id: %s. A transaction id is 64 hexadecimal characters; "+
				"this one has %d", getTransactionStatusRequest.TransactionID, err,
			len(getTransactionStatusRequest.TransactionID))
		return response, nil
	}

	// Check mempool first
	mempoolTransaction, isOrphan, found := context.Domain.MiningManager().GetTransactionNoClone(transactionID, true, true)
	if found && mempoolTransaction != nil {
		emptyHash, _ := externalapi.NewDomainHashFromString("")
		if isOrphan {
			return appmessage.NewGetTransactionStatusResponseMessage(appmessage.TransactionStatusOrphan, emptyHash, 0), nil
		}
		return appmessage.NewGetTransactionStatusResponseMessage(appmessage.TransactionStatusPending, emptyHash, 0), nil
	}

	// A transaction accepted by a recent chain block is found from its acceptance data, without scanning
	// every block this node holds. That is the transaction a wallet asks about: one it sent a minute
	// ago, which left the mempool because a block carrying it was merged.
	recentAcceptance, recentUnread := findRecentlyAcceptedTransaction(context, transactionID)
	if recentAcceptance != nil {
		return transactionStatusResponse(context, recentAcceptance)
	}

	// The search below reads every block this node holds, which is why GetBlockByTransactionID is
	// disabled in safe RPC mode. Reaching the same scan from here let any client start one per call
	// with a random transaction id. The search was not run, so the answer is unknown, not "not found".
	if context.Config.SafeRPC {
		response := &appmessage.GetTransactionStatusResponseMessage{
			Status: appmessage.TransactionStatusUnknown,
		}
		if recentUnread {
			response.Error = appmessage.RPCErrorf("transaction %s is not in the mempool, and the search of the "+
				"last %d chain blocks could not be completed; the full block search is disabled while the "+
				"node is in safe RPC mode", transactionID, maxChainBlocksSearchedFromTip)
			return response, nil
		}
		response.Error = appmessage.RPCErrorf("transaction %s is not in the mempool or accepted by the "+
			"last %d chain blocks; the full block search is disabled while the node is in safe RPC mode",
			transactionID, maxChainBlocksSearchedFromTip)
		return response, nil
	}

	emptyHash, _ := externalapi.NewDomainHashFromString("")
	// Try to find block
	block, err := context.Domain.Consensus().GetBlockByTransactionID(transactionID)
	if err != nil {
		// Only a completed search that found nothing is "not found". A search that could not be
		// completed is a fault in this node and has to be reported as one: answering "not found" tells
		// a wallet the transaction does not exist here, which may be false, and which it may act on by
		// rebroadcasting or by treating its funds as unspent.
		if errors.Is(err, consensus.ErrTransactionNotInAnyBlock) {
			if recentUnread {
				// The scan passes over blocks it cannot read, so with an unread chain it proves nothing.
				response := &appmessage.GetTransactionStatusResponseMessage{
					Status: appmessage.TransactionStatusUnknown,
				}
				response.Error = appmessage.RPCErrorf("transaction %s was not found, but the search of the last "+
					"%d chain blocks could not be completed", transactionID, maxChainBlocksSearchedFromTip)
				return response, nil
			}
			return appmessage.NewGetTransactionStatusResponseMessage(
				appmessage.TransactionStatusNotFound, emptyHash, 0), nil
		}
		return nil, err
	}

	blockHash := consensushashing.BlockHash(block)

	// Note what is deliberately NOT done here: concluding anything from the containing block having
	// no children.
	//
	// GetBlockByTransactionID scans the whole block store and returns whichever copy it meets first,
	// in an order that is arbitrary and differs between nodes. On a DAG the same transaction sits in
	// several blocks, so that scan can easily return a childless tip copy of a transaction the chain
	// merged and accepted long ago. Returning "pending, 0 confirmations" on that basis reported an
	// accepted transaction as unmerged - and did it before the acceptance search ever ran, so the
	// answer came from block topology rather than from any verdict.
	//
	// A transaction that genuinely has not been merged still reports pending: findTransactionAcceptance
	// finds no accepting block and the branch below says so. The difference is that it now says so
	// having looked.

	// Get confirmation info
	selectedParent, err := context.Domain.Consensus().GetVirtualSelectedParent()
	if err != nil {
		return nil, err
	}

	selectedParentInfo, err := context.Domain.Consensus().GetBlockInfo(selectedParent)
	if err != nil {
		return nil, err
	}

	blockInfo, err := context.Domain.Consensus().GetBlockInfo(blockHash)
	if err != nil {
		return nil, err
	}

	confirmations := confirmationsSince(selectedParentInfo.BlueScore, blockInfo.BlueScore)

	if blockInfo.BlockStatus == externalapi.StatusInvalid && !recentUnread {
		return appmessage.NewGetTransactionStatusResponseMessage(appmessage.TransactionStatusInvalid, emptyHash, 0), nil
	}

	// Whether a transaction was accepted is decided by the chain block that MERGED the block carrying
	// it, not by that block's own status. Most blocks carrying a transaction are not on the selected
	// chain and stay StatusUTXOPendingVerification permanently, which is correct for them and says
	// nothing about the transaction. Reading the containing block's status reported transactions the
	// chain had accepted as "pending" indefinitely, with their confirmation count climbing.
	acceptance, err := findTransactionAcceptance(context, blockHash, transactionID)
	if err != nil {
		return nil, err
	}

	if acceptance.inconclusive || (recentUnread && !acceptance.accepted) {
		// The node stopped looking, or could not read the chain, before reaching a verdict. Unknown is the
		// only honest answer: saying "pending" would be a claim about the transaction made from a fact about
		// the search.
		response := &appmessage.GetTransactionStatusResponseMessage{
			Status:        appmessage.TransactionStatusUnknown,
			Confirmations: confirmations,
		}
		response.Error = appmessage.RPCErrorf("could not determine whether transaction %s was accepted: "+
			"the search for the chain block that merged it could not be completed", transactionID)
		return response, nil
	}
	if acceptance.acceptingBlock == nil {
		// No chain block has merged it yet. Genuinely pending, whatever the containing block's status.
		return appmessage.NewGetTransactionStatusResponseMessage(
			appmessage.TransactionStatusPending, emptyHash, confirmations), nil
	}
	return transactionStatusResponse(context, acceptance)
}

// transactionStatusResponse turns a chain block's verdict into a response, counting confirmations
// from the block that accepted the transaction rather than from whichever block happened to carry
// it. Both lookup paths end here so they cannot drift apart in what they report.
func transactionStatusResponse(context *rpccontext.Context, acceptance *transactionAcceptance,
) (appmessage.Message, error) {
	selectedParent, err := context.Domain.Consensus().GetVirtualSelectedParent()
	if err != nil {
		return nil, err
	}
	selectedParentInfo, err := context.Domain.Consensus().GetBlockInfo(selectedParent)
	if err != nil {
		return nil, err
	}
	acceptingBlockInfo, err := context.Domain.Consensus().GetBlockInfo(acceptance.acceptingBlock)
	if err != nil {
		return nil, err
	}
	confirmations := confirmationsSince(selectedParentInfo.BlueScore, acceptingBlockInfo.BlueScore)

	switch {
	case !acceptance.accepted:
		// Merged and rejected - a duplicate of one already accepted, or a spend of something already
		// spent. That is a settled answer and must not be reported as still pending.
		return appmessage.NewGetTransactionStatusResponseMessage(
			appmessage.TransactionStatusInvalid, acceptance.acceptingBlock, confirmations), nil
	case confirmations >= confirmationsConsideredSettled:
		return appmessage.NewGetTransactionStatusResponseMessage(
			appmessage.TransactionStatusConfirmed, acceptance.acceptingBlock, confirmations), nil
	default:
		return appmessage.NewGetTransactionStatusResponseMessage(
			appmessage.TransactionStatusAccepted, acceptance.acceptingBlock, confirmations), nil
	}
}

// confirmationsSince counts a block's confirmations from the virtual selected parent's blue score, the selected
// parent itself being one. A block whose blue score is above the selected parent's - an unmerged tip with more blues
// but less blue work, or a block beyond a virtual that is still being resolved - is not in the selected parent's past
// and has none. The subtraction used to be done in place on unsigned values, so such a block wrapped to about 2^64
// confirmations, and a pending transaction was reported as buried under the whole history of the chain.
func confirmationsSince(selectedParentBlueScore, blockBlueScore uint64) uint64 {
	if blockBlueScore > selectedParentBlueScore {
		return 0
	}
	return selectedParentBlueScore - blockBlueScore + 1
}
