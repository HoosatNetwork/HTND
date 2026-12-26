package rpchandlers

import (
	"github.com/HoosatNetwork/HTND/v2/app/rpc/rpccontext"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/consensushashing"
	"github.com/pkg/errors"
)

// maxChainBlocksSearchedForAcceptance bounds how far up the selected chain to look for the chain
// block that merged a given block. A block is merged within a few chain blocks of itself, so this is
// generous; it exists so a transaction in a block that never gets merged cannot turn one RPC call
// into a walk to the tip.
// Generous rather than tight: Added runs from the common ancestor upward, so the block that merged a
// given block is normally within a handful of entries - but a transaction carried only by blocks off
// the selected chain can push the common ancestor far below it, and cutting the search short there
// produced a confident wrong answer instead of an admission that the node had stopped looking.
const maxChainBlocksSearchedForAcceptance = 20000

// maxChainBlocksSearchedFromTip bounds the fast path that looks for a transaction in recently
// accepted chain blocks. A transaction submitted to a node is mined within seconds on this chain, so
// the block that accepted it is a short walk back from virtual - and finding it there costs a few
// acceptance-data reads instead of a scan of every block the node holds.
const maxChainBlocksSearchedFromTip = 2000

// findRecentlyAcceptedTransaction looks for a transaction in the acceptance data of chain blocks near
// the tip, walking back from virtual's selected parent.
//
// The general lookup is a scan of the entire block store, taking the consensus lock once per block.
// On a node with millions of blocks that is slow enough to be unusable for the case people actually
// ask about - "I just submitted this, where is it" - and any error along the way used to come back as
// "not found", which reads as an answer about the transaction rather than about the search. A
// transaction accepted in the last few thousand chain blocks is found here in a fraction of the time,
// and the answer carries the accepting block with it.
//
// Only an acceptance is returned. Walking back from the tip meets the latest chain blocks first, and
// once one chain block accepts a transaction every later one that merges another copy of it rejects
// that copy as a duplicate - so the first mention found from the tip is usually such a rejection, and
// reporting it would call an accepted transaction invalid. A rejection is walked past; whether it is
// the transaction's real fate is for findTransactionAcceptance, which walks the chain upward.
//
// Returns nil when no acceptance is in that window, which is not a verdict - the caller falls back to
// the full search. unread tells that a part of the window could not be read, so that the acceptance may be
// there: a full search that starts from another block carrying the transaction does not pass that part again.
func findRecentlyAcceptedTransaction(context *rpccontext.Context,
	transactionID *externalapi.DomainTransactionID,
) (acceptance *transactionAcceptance, unread bool) {
	current, err := context.Domain.Consensus().GetVirtualSelectedParent()
	if err != nil {
		return nil, true
	}

	for i := 0; i < maxChainBlocksSearchedFromTip && current != nil; i++ {
		if current.Equal(context.Config.NetParams().GenesisHash) {
			// The genesis merged nothing and has no acceptance data to miss.
			return nil, unread
		}

		acceptanceData, acceptanceErr := context.Domain.Consensus().GetBlockAcceptanceData(current)
		if acceptanceErr == nil {
			if _, accepted := verdictForTransaction(acceptanceData, transactionID); accepted {
				return &transactionAcceptance{acceptingBlock: current, accepted: true}, false
			}
		}

		blockInfo, err := context.Domain.Consensus().GetBlockInfo(current)
		if err != nil || blockInfo.SelectedParent == nil {
			// A block this node does not hold, or holds without its parent data, ends the walk before the
			// window is searched.
			return nil, true
		}
		unread = unread || acceptanceErr != nil
		current = blockInfo.SelectedParent
	}
	return nil, unread
}

// transactionAcceptance is what a chain block decided about one transaction.
type transactionAcceptance struct {
	// acceptingBlock is the chain block that merged the block carrying the transaction. Nil when no
	// verdict was found.
	acceptingBlock *externalapi.DomainHash

	// accepted is that block's verdict. A merged transaction can be rejected - a duplicate of one
	// already accepted, or a spend of something already spent - and rejected is a settled answer, not
	// a pending one.
	accepted bool

	// inconclusive means the search ran out of room, or could not read part of the chain, before
	// reaching a verdict, rather than establishing that no chain block has merged the transaction. The
	// two must not be reported the same way: "not merged yet" is a claim about the transaction, while
	// this is a statement about how far the node looked. Reporting a truncated search as "pending" is
	// how one node came back PENDING for a transaction another node reported CONFIRMED, with 15,000
	// confirmations on both.
	inconclusive bool
}

// findTransactionAcceptance answers who accepted a transaction, and whether they did.
//
// Acceptance is a property of the chain block that MERGED the transaction, never of the block that
// contains it. On a DAG a transaction is routinely carried by several blocks, and all but the one on
// the selected chain stay StatusUTXOPendingVerification for good - correctly, because a non-chain
// block never has its own UTXO state resolved. Reading the containing block's status therefore
// reports a transaction the chain accepted long ago as "pending", forever, with its confirmation
// count climbing all the while. That is what a wallet was being told.
//
// So walk the selected chain up from the containing block and ask each chain block's acceptance data
// whether it merged that block; the first that did is the one whose verdict counts.
func findTransactionAcceptance(context *rpccontext.Context, containingBlock *externalapi.DomainHash,
	transactionID *externalapi.DomainTransactionID,
) (*transactionAcceptance, error) {
	// One chain block more than is searched, so that the loop below can tell a search that ran out of
	// room from a chain that ended.
	chainPath, err := context.Domain.Consensus().GetVirtualSelectedParentChainFromBlockWithLimit(
		containingBlock, maxChainBlocksSearchedForAcceptance+1, 0)
	fromPruningPoint := false
	if errors.Is(err, model.ErrChainMeetsAtVirtualGenesis) {
		// The containing block was in the anticone of the pruning point when it was inserted, and its
		// selected parent was pruned. Search up from the current pruning point. The chain block that
		// merged it may be at or below that point by now, and another block carrying the transaction
		// may have had it accepted there, so only an acceptance found above it is an answer.
		fromPruningPoint = true
		var pruningPoint *externalapi.DomainHash
		pruningPoint, err = context.Domain.Consensus().PruningPoint()
		if err == nil {
			chainPath, err = context.Domain.Consensus().GetVirtualSelectedParentChainFromBlockWithLimit(
				pruningPoint, maxChainBlocksSearchedForAcceptance+1, 0)
		}
		if err != nil {
			return &transactionAcceptance{inconclusive: true}, nil
		}
	}
	if err != nil {
		// A block that no chain block has merged yet still has a chain path, so this is a failed read,
		// or a block that is gone since the caller found it. Nothing was searched.
		return &transactionAcceptance{inconclusive: true}, nil
	}

	var firstRejection *externalapi.DomainHash
	unreadChainBlock := false
	for i, chainBlock := range chainPath.Added {
		if i >= maxChainBlocksSearchedForAcceptance {
			// Out of room, not out of chain. Say so rather than implying the transaction is unmerged.
			return &transactionAcceptance{inconclusive: true}, nil
		}
		acceptanceData, err := context.Domain.Consensus().GetBlockAcceptanceData(chainBlock)
		if err != nil {
			// This chain block's acceptance data could not be read. Keep looking: an acceptance found
			// elsewhere is still the answer, but without one this block may hold it.
			unreadChainBlock = true
			continue
		}

		mergedHere, acceptedHere := verdictForTransaction(acceptanceData, transactionID)
		if !mergedHere {
			continue
		}
		if acceptedHere {
			return &transactionAcceptance{acceptingBlock: chainBlock, accepted: true}, nil
		}
		// Merged and rejected here - but that is not yet the answer. The same transaction is carried
		// by several blocks on a DAG, and once one chain block accepts it every later chain block
		// that merges another copy rejects that copy. Stopping at the first mention therefore
		// reported a transaction as invalid whenever the walk happened to reach a later copy first,
		// and which copy is reached first depends on which containing block the block-store scan
		// returned - an arbitrary order that differs between nodes. Two nodes were observed
		// disagreeing on thirty of forty-one transactions this way.
		//
		// So remember the rejection and keep looking. Acceptance anywhere on the chain settles it;
		// only a walk that finishes having seen nothing but rejections reports one.
		if firstRejection == nil {
			firstRejection = chainBlock
		}
	}

	if fromPruningPoint || unreadChainBlock {
		// The chain at and below the pruning point, or a chain block above, was not searched.
		return &transactionAcceptance{inconclusive: true}, nil
	}
	if firstRejection != nil {
		return &transactionAcceptance{acceptingBlock: firstRejection, accepted: false}, nil
	}
	return &transactionAcceptance{}, nil
}

// verdictForTransaction reads one chain block's acceptance data for a transaction's fate.
//
// The verdict belongs to the TRANSACTION, not to one copy of it. A chain block merges every block in
// its merge set, so when several of them carry the same transaction its acceptance data holds one
// entry per carrier - exactly one accepted, the rest rejected as duplicates. Reading only the entry
// for the block the transaction happened to be found in therefore reports a perfectly good
// transaction as invalid whenever the block-store scan landed on a duplicate, which on a DAG is most
// of the time. Accepted anywhere in this block's acceptance data means accepted.
func verdictForTransaction(acceptanceData externalapi.AcceptanceData,
	transactionID *externalapi.DomainTransactionID,
) (merged bool, accepted bool) {
	for _, blockAcceptanceData := range acceptanceData {
		for _, transactionAcceptanceData := range blockAcceptanceData.TransactionAcceptanceData {
			if !consensushashing.TransactionID(transactionAcceptanceData.Transaction).Equal(transactionID) {
				continue
			}
			merged = true
			if transactionAcceptanceData.IsAccepted {
				accepted = true
			}
		}
	}
	return merged, accepted
}
