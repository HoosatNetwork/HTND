package consensusstatemanager

import (
	"container/heap"
	"sort"

	"github.com/HoosatNetwork/HTND/v2/domain/consensus/database"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/constants"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/logger"
	"github.com/HoosatNetwork/HTND/v2/util/staging"
	"github.com/pkg/errors"
)

// resolveCandidateTips returns the DAG tips with every disqualified tip replaced as calculateNewTips replaces it. A tip
// ResolveVirtual disqualifies stays in the stored tips until the next block is added, and it would hide the valid blocks
// below it: virtual's next pending tip would be a lighter one, and the completely resolved path picks virtual's parents
// only from tips no heavier than that. RecomputeVirtual picks virtual's parents from the same set.
func (csm *consensusStateManager) resolveCandidateTips(stagingArea *model.StagingArea) ([]*externalapi.DomainHash, error) {
	tips, err := csm.consensusStateStore.Tips(stagingArea, csm.databaseContext)
	if err != nil {
		return nil, err
	}
	candidates := make([]*externalapi.DomainHash, 0, len(tips))
	var disqualifiedTips []*externalapi.DomainHash
	for _, tip := range tips {
		status, err := csm.blockStatusStore.Get(csm.databaseContext, stagingArea, tip)
		if err != nil && !database.IsNotFoundError(err) {
			return nil, err
		}
		if err == nil && status == externalapi.StatusDisqualifiedFromChain {
			disqualifiedTips = append(disqualifiedTips, tip)
			continue
		}
		candidates = append(candidates, tip) // a tip without a status is left to the callers, as before
	}
	candidates, err = csm.appendAncestorsCoveredOnlyByDisqualified(stagingArea, candidates, disqualifiedTips)
	if err != nil {
		return nil, err
	}
	return csm.dropTipsInPastOfOtherTips(stagingArea, candidates)
}

func (csm *consensusStateManager) tipsInDecreasingGHOSTDAGParentSelectionOrder(stagingArea *model.StagingArea) ([]*externalapi.DomainHash, error) {
	tips, err := csm.resolveCandidateTips(stagingArea)
	if err != nil {
		return nil, err
	}

	var sortErr error
	sort.Slice(tips, func(i, j int) bool {
		selectedParent, err := csm.ghostdagManager.ChooseSelectedParent(stagingArea, tips[i], tips[j])
		if err != nil {
			sortErr = err
			return false
		}

		return selectedParent.Equal(tips[i])
	})
	if sortErr != nil {
		return nil, sortErr
	}
	return tips, nil
}

func (csm *consensusStateManager) tipsInDecreasingDAGKnightOrder(stagingArea *model.StagingArea) ([]*externalapi.DomainHash, error) {
	tips, err := csm.resolveCandidateTips(stagingArea)
	if err != nil {
		return nil, err
	}
	return csm.orderTipsByDAGKnight(stagingArea, tips)
}

func (csm *consensusStateManager) orderTipsByDAGKnight(stagingArea *model.StagingArea, tips []*externalapi.DomainHash) ([]*externalapi.DomainHash, error) {
	ordered := make([]*externalapi.DomainHash, 0, len(tips))
	err := csm.visitTipsInDAGKnightOrder(stagingArea, tips, func(tip *externalapi.DomainHash) (bool, error) {
		ordered = append(ordered, tip)
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	return ordered, nil
}

// visitTipsInDAGKnightOrder calls visit on tips in DAGKnight tip order until visit returns true. The order is built one
// pick at a time: OrderDAG over the sub-DAG of the remaining tips (dagKnightSubDAG) picks the next tip, which is then
// removed. Past constants.MaxDAGKnightTips picks the remaining tips follow in GHOSTDAG parent-selection order, and tips
// without GHOSTDAG data come last. Each pick costs an OrderDAG call, so a caller that stops early pays only for the picks
// it looked at; the tips it is shown are the same as orderTipsByDAGKnight's, in the same order.
func (csm *consensusStateManager) visitTipsInDAGKnightOrder(stagingArea *model.StagingArea, tips []*externalapi.DomainHash,
	visit func(tip *externalapi.DomainHash) (stop bool, err error),
) error {
	visitAll := func(hashes []*externalapi.DomainHash) (bool, error) {
		for _, tip := range hashes {
			stop, err := visit(tip)
			if err != nil || stop {
				return stop, err
			}
		}
		return false, nil
	}
	if len(tips) <= 1 {
		_, err := visitAll(tips)
		return err
	}

	withGD := make([]*externalapi.DomainHash, 0, len(tips))
	withoutGD := make([]*externalapi.DomainHash, 0)
	for _, tip := range tips {
		_, err := csm.ghostdagDataStore.Get(csm.databaseContext, stagingArea, tip, false)
		if database.IsNotFoundError(err) {
			withoutGD = append(withoutGD, tip)
			continue
		}
		if err != nil {
			return err
		}
		withGD = append(withGD, tip)
	}

	remaining := withGD
	picks := 0
	for len(remaining) > 1 && picks < constants.MaxDAGKnightTips {
		subDAG, err := csm.dagKnightSubDAG(stagingArea, remaining)
		if err != nil {
			return err
		}
		selectedTip, _, err := csm.ghostdagManager.OrderDAG(stagingArea, subDAG)
		if err != nil {
			return err
		}

		pickedIdx := -1
		for i, tip := range remaining {
			if tip.Equal(selectedTip) {
				pickedIdx = i
				break
			}
		}
		if pickedIdx < 0 {
			break
		}
		picked := remaining[pickedIdx]
		remaining = append(remaining[:pickedIdx:pickedIdx], remaining[pickedIdx+1:]...)
		picks++
		stop, err := visit(picked)
		if err != nil || stop {
			return err
		}
	}

	if len(remaining) > 1 {
		var sortErr error
		sort.Slice(remaining, func(i, j int) bool {
			selectedParent, err := csm.ghostdagManager.ChooseSelectedParent(stagingArea, remaining[i], remaining[j])
			if err != nil {
				sortErr = err
				return false
			}
			return selectedParent.Equal(remaining[i])
		})
		if sortErr != nil {
			return sortErr
		}
	}

	if stop, err := visitAll(remaining); err != nil || stop {
		return err
	}
	_, err := visitAll(withoutGD)
	return err
}

type subDAGHeapItem struct {
	hash      *externalapi.DomainHash
	blueScore uint64
}

type subDAGMaxHeap []subDAGHeapItem

func (h subDAGMaxHeap) Len() int { return len(h) }
func (h subDAGMaxHeap) Less(i, j int) bool {
	if h[i].blueScore != h[j].blueScore {
		return h[i].blueScore > h[j].blueScore
	}
	return h[j].hash.Less(h[i].hash)
}
func (h subDAGMaxHeap) Swap(i, j int)       { h[i], h[j] = h[j], h[i] }
func (h *subDAGMaxHeap) Push(x interface{}) { *h = append(*h, x.(subDAGHeapItem)) }
func (h *subDAGMaxHeap) Pop() interface{} {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

// dagKnightSubDAGAncestorLookups bounds the selected-parent walk that looks for the tips' latest common chain
// ancestor. The walk runs before the window's size limit applies, and a tip on a long branch would otherwise make it
// read that whole branch back to the split while ResolveVirtual holds the consensus lock.
const dagKnightSubDAGAncestorLookups = 4 * constants.MaxOrderDAGSize

// dagKnightSubDAG collects the window OrderDAG orders the tips over: the tips and the blocks below them down to their
// latest common chain ancestor g (excluded), at most constants.MaxOrderDAGSize blocks.
//
//   - At most constants.MaxOrderDAGSize tips seed the window, highest blue score first (larger hash on a tie). A tip
//     left out cannot be OrderDAG's pick, so the caller orders it after the picks (visitTipsInDAGKnightOrder).
//   - Blocks are admitted in decreasing blue score as they come off the heap, not as they are found, so when the window
//     fills up the last slots go to the highest-scored blocks still waiting.
//   - If g is not found within dagKnightSubDAGAncestorLookups selected-parent lookups, the window is built without the
//     cut at g: it is still bounded, and OrderDAG still orders the tips over it.
func (csm *consensusStateManager) dagKnightSubDAG(stagingArea *model.StagingArea, tips []*externalapi.DomainHash) ([]*externalapi.DomainHash, error) {
	seeds := make([]subDAGHeapItem, 0, len(tips))
	seen := make(map[externalapi.DomainHash]struct{}, len(tips))
	for _, tip := range tips {
		if _, ok := seen[*tip]; ok {
			continue
		}
		seen[*tip] = struct{}{}
		gd, err := csm.ghostdagDataStore.Get(csm.databaseContext, stagingArea, tip, false)
		if err != nil {
			return nil, err
		}
		seeds = append(seeds, subDAGHeapItem{hash: tip, blueScore: gd.BlueScore()})
	}
	sort.Slice(seeds, func(i, j int) bool { return subDAGMaxHeap(seeds).Less(i, j) })
	if len(seeds) > constants.MaxOrderDAGSize {
		seeds = seeds[:constants.MaxOrderDAGSize]
	}
	if len(seeds) == 0 {
		return nil, nil
	}

	g, found, err := csm.latestCommonChainAncestorWithin(stagingArea, seeds, dagKnightSubDAGAncestorLookups)
	if err != nil {
		return nil, err
	}
	hasCommonAncestor := found && !g.Equal(model.VirtualGenesisBlockHash)
	var gBlueScore uint64
	if hasCommonAncestor {
		gGD, err := csm.ghostdagDataStore.Get(csm.databaseContext, stagingArea, g, false)
		if err != nil {
			return nil, err
		}
		gBlueScore = gGD.BlueScore()
	}

	subDAG := make([]*externalapi.DomainHash, 0, min(constants.MaxOrderDAGSize, len(seeds)*8))
	admitted := make(map[externalapi.DomainHash]struct{}, constants.MaxOrderDAGSize)
	queued := make(map[externalapi.DomainHash]struct{}, constants.MaxOrderDAGSize)
	h := &subDAGMaxHeap{}
	for _, seed := range seeds {
		admitted[*seed.hash] = struct{}{}
		queued[*seed.hash] = struct{}{}
		subDAG = append(subDAG, seed.hash)
		heap.Push(h, seed)
	}

	for h.Len() > 0 && len(subDAG) < constants.MaxOrderDAGSize {
		cur := heap.Pop(h).(subDAGHeapItem)
		if _, ok := admitted[*cur.hash]; !ok {
			admitted[*cur.hash] = struct{}{}
			subDAG = append(subDAG, cur.hash)
			if len(subDAG) >= constants.MaxOrderDAGSize {
				break
			}
		}
		parents, err := csm.dagTopologyManager.Parents(stagingArea, cur.hash)
		if err != nil {
			return nil, err
		}
		for _, parent := range parents {
			if parent == nil || parent.Equal(model.VirtualGenesisBlockHash) {
				continue
			}
			if _, ok := queued[*parent]; ok {
				continue
			}
			if hasCommonAncestor && parent.Equal(g) {
				continue
			}
			parentGD, err := csm.ghostdagDataStore.Get(csm.databaseContext, stagingArea, parent, false)
			if database.IsNotFoundError(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if hasCommonAncestor {
				if parentGD.BlueScore() <= gBlueScore {
					continue
				}
				inFutureG, err := csm.dagTopologyManager.IsAncestorOf(stagingArea, g, parent)
				if err != nil {
					return nil, err
				}
				if !inFutureG {
					continue
				}
			}
			queued[*parent] = struct{}{}
			heap.Push(h, subDAGHeapItem{hash: parent, blueScore: parentGD.BlueScore()})
		}
	}

	return subDAG, nil
}

// latestCommonChainAncestorWithin returns the latest block on the selected-parent chains of all the given blocks (each
// chain includes the block itself and ends at model.VirtualGenesisBlockHash), walking the chains pairwise down to
// where they meet. It gives up after maxLookups selected-parent reads and returns found=false: an ancestor it did not
// reach is not reported as a split.
func (csm *consensusStateManager) latestCommonChainAncestorWithin(stagingArea *model.StagingArea,
	blocks []subDAGHeapItem, maxLookups int,
) (ancestor *externalapi.DomainHash, found bool, err error) {
	selectedParents := make(map[externalapi.DomainHash]*externalapi.DomainHash)
	lookups := 0
	selectedParent := func(block *externalapi.DomainHash) (*externalapi.DomainHash, bool, error) {
		if block.Equal(model.VirtualGenesisBlockHash) {
			return model.VirtualGenesisBlockHash, true, nil
		}
		if sp, ok := selectedParents[*block]; ok {
			return sp, true, nil
		}
		if lookups >= maxLookups {
			return nil, false, nil
		}
		lookups++
		gd, err := csm.ghostdagDataStore.Get(csm.databaseContext, stagingArea, block, false)
		if err != nil {
			return nil, false, err
		}
		sp := gd.SelectedParent()
		if sp == nil {
			sp = model.VirtualGenesisBlockHash
		}
		selectedParents[*block] = sp
		return sp, true, nil
	}

	g := blocks[0].hash
	for _, item := range blocks[1:] {
		tip := item.hash
		if g.Equal(model.VirtualGenesisBlockHash) {
			break
		}
		if g.Equal(tip) {
			continue
		}
		seenA := map[externalapi.DomainHash]struct{}{*g: {}}
		seenB := map[externalapi.DomainHash]struct{}{*tip: {}}
		x, y := g, tip
		var meeting *externalapi.DomainHash
		for meeting == nil {
			xDone := x.Equal(model.VirtualGenesisBlockHash)
			yDone := y.Equal(model.VirtualGenesisBlockHash)
			if xDone && yDone {
				meeting = model.VirtualGenesisBlockHash
				break
			}
			if !xDone {
				next, ok, err := selectedParent(x)
				if err != nil || !ok {
					return nil, false, err
				}
				x = next
				if _, ok := seenB[*x]; ok {
					meeting = x
					break
				}
				seenA[*x] = struct{}{}
			}
			if !yDone {
				next, ok, err := selectedParent(y)
				if err != nil || !ok {
					return nil, false, err
				}
				y = next
				if _, ok := seenA[*y]; ok {
					meeting = y
					break
				}
				seenB[*y] = struct{}{}
			}
		}
		g = meeting
	}
	return g, true, nil
}

func (csm *consensusStateManager) orderedCandidateTips(stagingArea *model.StagingArea) ([]*externalapi.DomainHash, error) {
	tips, needsDAGKnightOrder, err := csm.candidateTipsForResolve(stagingArea)
	if err != nil {
		return nil, err
	}
	if needsDAGKnightOrder {
		return csm.orderTipsByDAGKnight(stagingArea, tips)
	}
	return tips, nil
}

// candidateTipsForResolve returns the candidate tips ResolveVirtual walks. From block version 6 they are returned
// unordered with needsDAGKnightOrder set: they are ordered by DAGKnight's OrderDAG over the sub-DAG between them and
// their latest common chain ancestor, which is expensive, so ResolveVirtual orders them only when the order can change
// its choice. Below version 6 they are returned in GHOSTDAG parent-selection order.
func (csm *consensusStateManager) candidateTipsForResolve(stagingArea *model.StagingArea) (
	tips []*externalapi.DomainHash, needsDAGKnightOrder bool, err error,
) {
	virtualVersion := constants.GetBlockVersion()
	virtualGHOSTDAGData, err := csm.ghostdagDataStore.Get(csm.databaseContext, stagingArea, model.VirtualBlockHash, false)
	if err != nil && !database.IsNotFoundError(err) {
		return nil, false, err
	}
	if err == nil {
		virtualVersion, err = csm.versionOfChildOf(stagingArea, virtualGHOSTDAGData.SelectedParent())
		if err != nil {
			return nil, false, err
		}
	}
	if virtualVersion >= 6 {
		tips, err = csm.resolveCandidateTips(stagingArea)
		return tips, true, err
	}
	tips, err = csm.tipsInDecreasingGHOSTDAGParentSelectionOrder(stagingArea)
	return tips, false, err
}

// tipStatusIfUsable checks finality (using knownFinalityViolatingTips) and returns the tip's
// status and usable=true iff it is StatusUTXOValid or StatusUTXOPendingVerification.
func (csm *consensusStateManager) tipStatusIfUsable(stagingArea *model.StagingArea, tip *externalapi.DomainHash) (externalapi.BlockStatus, bool, error) {
	log.Debugf("Resolving tip %s", tip)

	// isViolatingFinality is monotonic - the finality/pruning point it checks against only moves
	// forward, so a tip confirmed violating it once can never pass later - see
	// knownFinalityViolatingTips' own comment.
	if csm.knownFinalityViolatingTips.Contains(tip) {
		log.Debugf("Tip %s is already known to violate finality, skipping the check", tip)
		return externalapi.StatusInvalid, false, nil
	}

	isViolatingFinality, shouldNotify, err := csm.isViolatingFinality(stagingArea, tip)
	if err != nil {
		return externalapi.StatusInvalid, false, err
	}

	if isViolatingFinality {
		csm.knownFinalityViolatingTips.Add(tip)
		log.Infof("Tip %s is violating finality", tip)
		if shouldNotify {
			// TODO: Send finality conflict notification
			log.Warnf("Skipping %s tip resolution because it violates finality", tip)
		}
		return externalapi.StatusInvalid, false, nil
	}

	status, err := csm.blockStatusStore.Get(csm.databaseContext, stagingArea, tip)
	log.Debugf("Tip status %s", status)
	if err != nil {
		return externalapi.StatusInvalid, false, err
	}
	usable := status == externalapi.StatusUTXOValid || status == externalapi.StatusUTXOPendingVerification
	return status, usable, nil
}

func (csm *consensusStateManager) findNextPendingTip(stagingArea *model.StagingArea) (*externalapi.DomainHash, externalapi.BlockStatus, error) {
	orderedTips, err := csm.orderedCandidateTips(stagingArea)
	if err != nil {
		return nil, externalapi.StatusInvalid, err
	}

	for _, tip := range orderedTips {
		status, usable, err := csm.tipStatusIfUsable(stagingArea, tip)
		if err != nil {
			return nil, externalapi.StatusInvalid, err
		}
		if usable {
			return tip, status, nil
		}
	}

	return csm.findPendingTipInHeadersChain(stagingArea, orderedTips)
}

func (csm *consensusStateManager) findPendingTipInHeadersChain(stagingArea *model.StagingArea, orderedTips []*externalapi.DomainHash) (*externalapi.DomainHash, externalapi.BlockStatus, error) {
	// If no pending tip found among DAG tips, check the headers selected parent chain.
	// This handles the case where blocks in the selected chain are not yet tips
	// (e.g., during IBD when bodies are being synced and blocks have StatusHeaderOnly).
	log.Debugf("No pending tip found among DAG tips, checking headers selected parent chain")
	headerSelectedTip, err := csm.headersSelectedTipStore.HeadersSelectedTip(csm.databaseContext, stagingArea)
	if err != nil {
		log.Warnf("Failed to get headers selected tip: %v", err)
	} else if headerSelectedTip != nil {
		currentHash := headerSelectedTip
		for {
			status, err := csm.blockStatusStore.Get(csm.databaseContext, stagingArea, currentHash)
			if database.IsNotFoundError(err) {
				log.Debugf("Block %s not found in status store, walking up selected parent chain", currentHash)
				break
			}
			if err != nil {
				log.Warnf("Failed to get status for block %s: %v", currentHash, err)
				break
			}
			if status == externalapi.StatusUTXOValid || status == externalapi.StatusUTXOPendingVerification {
				log.Debugf("Found pending block %s in selected parent chain with status %s", currentHash, status)
				return currentHash, status, nil
			}
			// Continue walking up the selected parent chain
			ghostdagData, err := csm.ghostdagDataStore.Get(csm.databaseContext, stagingArea, currentHash, false)
			if database.IsNotFoundError(err) {
				log.Debugf("GHOSTDAG data not found for %s, walking up", currentHash)
				break
			}
			if err != nil {
				log.Warnf("Failed to get GHOSTDAG data for block %s: %v", currentHash, err)
				break
			}
			nextHash := ghostdagData.SelectedParent()
			if nextHash == nil {
				break
			}
			if nextHash.Equal(csm.genesisHash) {
				// Genesis block should be StatusUTXOValid
				return nextHash, externalapi.StatusUTXOValid, nil
			}
			currentHash = nextHash
		}
	}

	log.Infof("None of the tips were valid or pending, so printing all the statuses")
	for _, tip := range orderedTips {
		status, err := csm.blockStatusStore.Get(csm.databaseContext, stagingArea, tip)
		if err != nil {
			log.Infof("Error happened fetching status: %s", err)
		}
		log.Infof("Status: %s", status)
	}

	return nil, externalapi.StatusInvalid, errors.Errorf(
		"no pending tip: all %d tips are disqualified/invalid", len(orderedTips))
}

// getGHOSTDAGLowerTips returns the set of tips which are lower in GHOSTDAG parent selection order than `pendingTip`. i.e.,
// they can be added to virtual parents but `pendingTip` will remain the virtual selected parent
func (csm *consensusStateManager) getGHOSTDAGLowerTips(stagingArea *model.StagingArea, pendingTip *externalapi.DomainHash,
	tips []*externalapi.DomainHash,
) ([]*externalapi.DomainHash, error) {
	lowerTips := []*externalapi.DomainHash{pendingTip}
	for _, tip := range tips {
		if tip.Equal(pendingTip) {
			continue
		}
		selectedParent, err := csm.ghostdagManager.ChooseSelectedParent(stagingArea, tip, pendingTip)
		if err != nil {
			return nil, err
		}
		if selectedParent.Equal(pendingTip) {
			lowerTips = append(lowerTips, tip)
		}
	}
	return lowerTips, nil
}

// firstUsableTipNotIn returns the first of tips that is not in excluded and is usable for resolving (not violating
// finality, and UTXO-valid or pending verification), or nil if there is none.
func (csm *consensusStateManager) firstUsableTipNotIn(stagingArea *model.StagingArea, tips,
	excluded []*externalapi.DomainHash,
) (*externalapi.DomainHash, error) {
	excludedSet := make(map[externalapi.DomainHash]struct{}, len(excluded))
	for _, tip := range excluded {
		excludedSet[*tip] = struct{}{}
	}
	for _, tip := range tips {
		if _, ok := excludedSet[*tip]; ok {
			continue
		}
		_, usable, err := csm.tipStatusIfUsable(stagingArea, tip)
		if err != nil {
			return nil, err
		}
		if usable {
			return tip, nil
		}
	}
	return nil, nil
}

// RecomputeVirtual re-picks virtual's parents from the current tips and re-colors virtual from
// scratch, then commits.
//
// Virtual is only ever re-colored as a side effect of a block arriving (AddBlock -> updateVirtual) or
// of an IBD run finishing (resolveVirtual). A node whose DAG has stopped moving therefore keeps
// whatever GHOSTDAG data virtual was last stored with, forever - which is exactly the situation where
// that data is most likely to be the thing that is wrong, and where nothing will ever fix it on its
// own. This gives that repair an explicit trigger.
//
// It deliberately goes through pickVirtualParents rather than reusing virtual's existing parents:
// re-coloring alone would leave a parent set that was chosen under the bad coloring in place, and
// boundedMergeBreakingParents is precisely the filter that needs to run again over the corrected one.
func (csm *consensusStateManager) RecomputeVirtual() error {
	onEnd := logger.LogAndMeasureExecutionTime(log, "csm.RecomputeVirtual")
	defer onEnd()

	readStagingArea := model.NewStagingArea()
	tips, err := csm.resolveCandidateTips(readStagingArea)
	if err != nil {
		return err
	}
	log.Infof("Recomputing virtual from %d tips", len(tips))

	virtualParents, err := csm.pickVirtualParents(readStagingArea, tips)
	if err != nil {
		return err
	}
	log.Infof("Recomputed virtual parents: %d of %d tips selected", len(virtualParents), len(tips))

	updateVirtualStagingArea := model.NewStagingArea()
	_, err = csm.updateVirtualWithParents(updateVirtualStagingArea, virtualParents)
	if err != nil {
		return err
	}

	return staging.CommitAllChanges(csm.databaseContext, updateVirtualStagingArea)
}

func (csm *consensusStateManager) ResolveVirtual(maxBlocksToResolve uint64) (*externalapi.VirtualChangeSet, bool, error) {
	onEnd := logger.LogAndMeasureExecutionTime(log, "csm.ResolveVirtual")
	defer onEnd()

	// We use a read-only staging area for some read-only actions, to avoid
	// confusion with the resolve/updateVirtual staging areas below
	readStagingArea := model.NewStagingArea()

	log.Debugf("Finding virtual selected parent")
	previousVirtualSelectedParent, err := csm.virtualSelectedParent(readStagingArea)
	if err != nil {
		return nil, false, err
	}
	log.Debugf("Previous virtual selected parent %s", previousVirtualSelectedParent)

	previousVirtualSelectedParentStatus, err := csm.blockStatusStore.Get(csm.databaseContext, readStagingArea,
		previousVirtualSelectedParent)
	if err != nil {
		return nil, false, err
	}

	log.Debugf("Finding next pending tip")
	candidateTips, needsDAGKnightOrder, err := csm.candidateTipsForResolve(readStagingArea)
	if err != nil {
		return nil, false, err
	}

	var pendingTip *externalapi.DomainHash
	var pendingTipStatus externalapi.BlockStatus
	var sawValidOrPendingTip bool
	var matchedValidSelectedParent bool
	rejectedLighterTips := make(map[externalapi.DomainHash]struct{})

	// canResolve reports whether ResolveVirtual can act on tip: it is usable and, when virtual's selected parent is
	// UTXO-valid, it is not that block and overcomes it. The next pending tip is the first such tip in the walk order.
	canResolve := func(tip *externalapi.DomainHash) (bool, externalapi.BlockStatus, error) {
		status, usable, err := csm.tipStatusIfUsable(readStagingArea, tip)
		if err != nil || !usable {
			return false, status, err
		}

		sawValidOrPendingTip = true
		if previousVirtualSelectedParentStatus == externalapi.StatusUTXOValid {
			if status == externalapi.StatusUTXOValid && previousVirtualSelectedParent.Equal(tip) {
				matchedValidSelectedParent = true
				return false, status, nil
			}

			tipIsNewSelectedParent, err := csm.isNewSelectedTip(readStagingArea, tip, previousVirtualSelectedParent)
			if err != nil {
				return false, status, err
			}
			if !tipIsNewSelectedParent {
				// Do not stop ResolveVirtual on a lighter tip while a heavier pending chain may come later in the order.
				log.Debugf("Pending tip %s does not overcome previous selected parent %s, which is UTXO-valid. "+
					"Checking remaining tips.", tip, previousVirtualSelectedParent)
				rejectedLighterTips[*tip] = struct{}{}
				return false, status, nil
			}
		}
		return true, status, nil
	}

	if !needsDAGKnightOrder {
		for _, tip := range candidateTips {
			ok, status, err := canResolve(tip)
			if err != nil {
				return nil, false, err
			}
			if ok {
				pendingTip, pendingTipStatus = tip, status
				break
			}
		}
	} else {
		// The tips are checked before they are ordered, because the order only matters when more than one tip can be
		// resolved: the walk takes the first of them in DAGKnight order, and with one or none every order gives the
		// same answer. That is the common case, and it skips OrderDAG entirely. With several, the order is built only
		// until the first of them comes up.
		resolvable := make(map[externalapi.DomainHash]externalapi.BlockStatus)
		var onlyResolvable *externalapi.DomainHash
		for _, tip := range candidateTips {
			ok, status, err := canResolve(tip)
			if err != nil {
				return nil, false, err
			}
			if ok {
				resolvable[*tip] = status
				onlyResolvable = tip
			}
		}
		switch len(resolvable) {
		case 0:
		case 1:
			pendingTip, pendingTipStatus = onlyResolvable, resolvable[*onlyResolvable]
		default:
			err = csm.visitTipsInDAGKnightOrder(readStagingArea, candidateTips, func(tip *externalapi.DomainHash) (bool, error) {
				status, ok := resolvable[*tip]
				if ok {
					pendingTip, pendingTipStatus = tip, status
				}
				return ok, nil
			})
			if err != nil {
				return nil, false, err
			}
		}
	}

	if pendingTip == nil {
		if sawValidOrPendingTip {
			if matchedValidSelectedParent {
				// Check if headers selected tip is beyond the valid selected parent (e.g., header-only blocks
				// ahead of it). If headers selected tip is just one of the lighter tips already skipped above,
				// keep virtual on its heavier valid selected parent.
				headerSelectedTip, err := csm.headersSelectedTipStore.HeadersSelectedTip(csm.databaseContext, readStagingArea)
				if err != nil {
					log.Warnf("Failed to check headers selected tip for early exit: %v", err)
					pendingTip = previousVirtualSelectedParent
					pendingTipStatus = previousVirtualSelectedParentStatus
				} else if headerSelectedTip != nil && !headerSelectedTip.Equal(previousVirtualSelectedParent) {
					if _, wasRejected := rejectedLighterTips[*headerSelectedTip]; wasRejected {
						return nil, true, nil
					}
					log.Debugf("Headers selected tip %s differs from pending tip %s, continuing resolution",
						headerSelectedTip, previousVirtualSelectedParent)
					pendingTip = previousVirtualSelectedParent
					pendingTipStatus = previousVirtualSelectedParentStatus
				} else {
					return nil, true, nil
				}
			} else {
				log.Debugf("No pending tip overcomes previous selected parent %s, which is UTXO-valid. "+
					"Keeping it as virtual's selected parent.", previousVirtualSelectedParent)
				return nil, true, nil
			}
		} else {
			pendingTip, pendingTipStatus, err = csm.findPendingTipInHeadersChain(readStagingArea, candidateTips)
			if err != nil {
				return nil, false, err
			}
		}
	}

	if pendingTip == nil {
		log.Warnf("None of the DAG tips are valid, because of %s", pendingTipStatus)
		return nil, false, nil
	}
	log.Debugf("Previous pending tip %s", pendingTip)

	if pendingTipStatus == externalapi.StatusUTXOValid && previousVirtualSelectedParent.Equal(pendingTip) {
		// Check if headers selected tip is beyond the pending tip.
		// If so, there are header-only blocks in the selected chain that need resolution.
		headerSelectedTip, err := csm.headersSelectedTipStore.HeadersSelectedTip(csm.databaseContext, readStagingArea)
		if err != nil {
			log.Warnf("Failed to check headers selected tip for early exit: %v", err)
			// Continue with resolution to be safe
		} else if headerSelectedTip != nil && !headerSelectedTip.Equal(pendingTip) {
			// Headers selected tip is different from pending tip - blocks need resolution
			log.Debugf("Headers selected tip %s differs from pending tip %s, continuing resolution", headerSelectedTip, pendingTip)
		} else {
			// No need to resolve - virtual is already at the headers selected tip
			return nil, true, nil
		}
	}
	log.Debugf("Pending tip was UTXO Valid and they were same, but headers tip differs or resolution needed")

	// Resolve a chunk from the pending chain
	resolveStagingArea := model.NewStagingArea()
	unverifiedBlocks, err := csm.getUnverifiedChainBlocks(resolveStagingArea, pendingTip)
	if err != nil {
		return nil, false, err
	}

	// Initially set the resolve processing point to the pending tip
	processingPoint := pendingTip
	log.Debugf("Processing point %s", processingPoint)

	// The pending tip must win the previous virtual selected parent by blue work (isNewSelectedTip)
	// before it can become virtual's selected parent - see the identical check and reasoning inside
	// the chunking branch below. That check used to run ONLY when there were more unverified blocks
	// than maxBlocksToResolve; a short backlog - the common case once a node is nearly caught up, since
	// every IBD round ends by calling ResolveVirtual - skipped it entirely, so a DAGKnight-ordered
	// pending tip with LESS blue work than the current selected parent still became virtual's selected
	// parent unconditionally, moving virtual off a heavier valid chain with no reorg backing it. See
	// HTN-211.
	pendingTipIsNewSelectedParent, err := csm.isNewSelectedTip(readStagingArea, pendingTip, previousVirtualSelectedParent)
	if err != nil {
		return nil, false, err
	}
	if !pendingTipIsNewSelectedParent {
		previousVirtualSelectedParentStatus, err := csm.blockStatusStore.Get(csm.databaseContext, readStagingArea,
			previousVirtualSelectedParent)
		if err != nil {
			return nil, false, err
		}
		if previousVirtualSelectedParentStatus == externalapi.StatusUTXOValid {
			// Routine, not exceptional: any block that loses the local tip race to an already-valid
			// selected parent takes this path - a pending tip on a DAG with more than one tip, not a
			// sign of anything wrong. Debug, not Warn.
			log.Debugf("Pending tip %s does not overcome previous selected parent %s, which is UTXO-valid. "+
				"Keeping it as virtual's selected parent.", pendingTip, previousVirtualSelectedParent)
			return nil, true, nil
		}
	}

	// Too many blocks to verify, so we only process a chunk and return
	if maxBlocksToResolve != 0 && uint64(len(unverifiedBlocks)) > maxBlocksToResolve {
		processingPointIndex := uint64(len(unverifiedBlocks)) - maxBlocksToResolve
		processingPoint = unverifiedBlocks[processingPointIndex]
		isNewVirtualSelectedParent, err := csm.isNewSelectedTip(readStagingArea, processingPoint, previousVirtualSelectedParent)
		if err != nil {
			return nil, false, err
		}

		// We must find a processing point which wins previous virtual selected parent
		// even if we process more than `maxBlocksToResolve` for that.
		// Otherwise, internal UTXO diff logic gets all messed up
		for !isNewVirtualSelectedParent {
			if processingPointIndex == 0 {
				// No block of the pending chain wins the previous virtual selected parent, so this is a lighter chain.
				// When the selected parent is UTXO-valid, virtual keeps it: resolving the lighter chain here and making
				// its tip virtual's only parent moved virtual off the heavier valid chain. The lighter chain stays
				// pending until one of its blocks overcomes the selected parent.
				previousVirtualSelectedParentStatus, err := csm.blockStatusStore.Get(csm.databaseContext, readStagingArea,
					previousVirtualSelectedParent)
				if err != nil {
					return nil, false, err
				}
				if previousVirtualSelectedParentStatus == externalapi.StatusUTXOValid {
					// Routine, not exceptional - see the identical check and reasoning above.
					log.Debugf("Pending tip %s does not overcome previous selected parent %s, which is UTXO-valid. "+
						"Keeping it as virtual's selected parent.", pendingTip, previousVirtualSelectedParent)
					return nil, true, nil
				}
				// If we've reached the pending tip and it still doesn't overcome the previous
				// virtual selected parent, this could happen in nearly synced scenarios where
				// GHOSTDAG data isn't fully consistent. Log a warning and process from the pending tip.
				log.Warnf("Pending tip %s does not overcome previous selected parent %s. Processing entire unverified chain from pending tip.", pendingTip, previousVirtualSelectedParent)
				processingPoint = pendingTip
				break
			}
			processingPointIndex--
			processingPoint = unverifiedBlocks[processingPointIndex]
			isNewVirtualSelectedParent, err = csm.isNewSelectedTip(readStagingArea, processingPoint, previousVirtualSelectedParent)
			if err != nil {
				return nil, false, err
			}
		}
		log.Debugf("Has more than %d blocks to resolve. Setting the resolve processing point to %s", maxBlocksToResolve, processingPoint)
	}

	// Keep the whole resolve chunk in a single staging area so late-IBD resolution
	// avoids repeated database commits for every intermediate block. This preserves
	// the same UTXO diff and status semantics while reducing I/O overhead.
	processingPointStatus, reversalData, err := csm.ResolveBlockStatus(
		resolveStagingArea, processingPoint, false)
	if err != nil {
		return nil, false, err
	}

	err = staging.CommitAllChanges(csm.databaseContext, resolveStagingArea)
	if err != nil {
		return nil, false, err
	}

	if processingPointStatus == externalapi.StatusUTXOValid && reversalData != nil {
		err = csm.ReverseUTXODiffs(processingPoint, reversalData)
		if err != nil {
			return nil, false, err
		}
	}

	isActualTip := processingPoint.Equal(pendingTip)
	isCompletelyResolved := isActualTip && processingPointStatus == externalapi.StatusUTXOValid

	updateVirtualStagingArea := model.NewStagingArea()

	virtualParents := []*externalapi.DomainHash{processingPoint}
	// If `isCompletelyResolved`, set virtual correctly with all tips which have less blue work than pending
	if isCompletelyResolved {
		candidateTips, err := csm.resolveCandidateTips(readStagingArea)
		if err != nil {
			return nil, false, err
		}
		// Store the candidate tips, so the tips no longer hold a disqualified tip that hides the valid blocks below it:
		// the consensus-level ResolveVirtual checks the stored tips for a usable one once resolving is done, and with a
		// disqualified tip on top of the only chain there would be none.
		storedTips, err := csm.consensusStateStore.Tips(readStagingArea, csm.databaseContext)
		if err != nil {
			return nil, false, err
		}
		if !sameParentSet(storedTips, candidateTips) {
			csm.consensusStateStore.StageTips(updateVirtualStagingArea, candidateTips)
		}
		lowerTips, err := csm.getGHOSTDAGLowerTips(readStagingArea, pendingTip, candidateTips)
		if err != nil {
			return nil, false, err
		}
		// The pending tip was the first tip in DAGKnight order that overcomes virtual's selected parent, not
		// necessarily the heaviest one, and virtual's parents come only from tips that do not overcome it. A usable
		// tip left out here would overcome the new selected parent on the next call, so the resolve is not complete
		// yet: report it, so the callers' resolve loops keep going instead of leaving virtual on this tip until the
		// next block arrives. Each such step moves virtual's selected parent strictly up in parent-selection order or
		// disqualifies a block, so the loop ends.
		heavierUsableTip, err := csm.firstUsableTipNotIn(readStagingArea, candidateTips, lowerTips)
		if err != nil {
			return nil, false, err
		}
		if heavierUsableTip != nil {
			log.Debugf("Tip %s overcomes the resolved tip %s, so the resolve is not complete yet",
				heavierUsableTip, pendingTip)
			isCompletelyResolved = false
		}
		log.Debugf("Picking virtual parents from relevant tips len: %d", len(lowerTips))

		virtualParents, err = csm.pickVirtualParents(readStagingArea, lowerTips)
		if err != nil {
			return nil, false, err
		}
		log.Debugf("Picked virtual parents: %s", virtualParents)
	}
	virtualUTXODiff, err := csm.updateVirtualWithParents(updateVirtualStagingArea, virtualParents)
	if err != nil {
		return nil, false, err
	}

	err = staging.CommitAllChanges(csm.databaseContext, updateVirtualStagingArea)
	if err != nil {
		return nil, false, err
	}

	selectedParentChainChanges, err := csm.dagTraversalManager.
		CalculateChainPath(updateVirtualStagingArea, previousVirtualSelectedParent, processingPoint)
	if err != nil {
		return nil, false, err
	}

	virtualParentsOutcome, err := csm.dagTopologyManager.Parents(updateVirtualStagingArea, model.VirtualBlockHash)
	if err != nil {
		return nil, false, err
	}

	// Add other stores if needed

	return &externalapi.VirtualChangeSet{
		VirtualSelectedParentChainChanges: selectedParentChainChanges,
		VirtualUTXODiff:                   virtualUTXODiff,
		VirtualParents:                    virtualParentsOutcome,
	}, isCompletelyResolved, nil
}
