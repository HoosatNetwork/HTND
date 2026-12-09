package ghostdagmanager

import (
	"hash/fnv"
	"sort"

	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/pkg/errors"
)

// makeUMCVotingKey creates a key for UMCVoting cache
func makeUMCVotingKey(g, u []*externalapi.DomainHash, e int) externalapi.DomainHash {
	h := fnv.New128a()

	sortedG := make([]*externalapi.DomainHash, len(g))
	copy(sortedG, g)
	sort.Slice(sortedG, func(i, j int) bool {
		return sortedG[i].Less(sortedG[j])
	})
	for _, gh := range sortedG {
		h.Write(gh.ByteSlice())
	}

	sortedU := make([]*externalapi.DomainHash, len(u))
	copy(sortedU, u)
	sort.Slice(sortedU, func(i, j int) bool {
		return sortedU[i].Less(sortedU[j])
	})
	for _, uh := range sortedU {
		h.Write(uh.ByteSlice())
	}

	h.Write([]byte{byte(e >> 24), byte(e >> 16), byte(e >> 8), byte(e)})

	digest := h.Sum(nil)
	var keyBytes [32]byte
	copy(keyBytes[:], digest)
	key, _ := externalapi.NewDomainHashFromByteSlice(keyBytes[:])
	return *key
}

func filterNil(s []*externalapi.DomainHash) []*externalapi.DomainHash {
	valid := make([]*externalapi.DomainHash, 0, len(s))
	for _, x := range s {
		if x != nil {
			valid = append(valid, x)
		}
	}
	return valid
}

func (gm *ghostdagManager) getTipsInG(stagingArea *model.StagingArea, G []*externalapi.DomainHash) []*externalapi.DomainHash {
	gSet := make(map[externalapi.DomainHash]struct{})
	for _, h := range G {
		gSet[*h] = struct{}{}
	}

	var tips []*externalapi.DomainHash
	for _, b := range G {
		children, _ := gm.dagTopologyManager.Children(stagingArea, b)
		hasChildInG := false
		for _, c := range children {
			if _, ok := gSet[*c]; ok {
				hasChildInG = true
				break
			}
		}
		if !hasChildInG {
			tips = append(tips, b)
		}
	}
	return tips
}

// OrderDAG implements Algorithm 2: KNIGHT DAG ordering algorithm from the DAGKnight paper
// This algorithm orders the blocks in a DAG by iteratively selecting the "best" tip based on rank and tie-breaking.
// Input: G - a block DAG represented as a set of block hashes
// Output: The selected tip of G, and a total ordering over all blocks in G
func (gm *ghostdagManager) OrderDAG(stagingArea *model.StagingArea, G []*externalapi.DomainHash) (*externalapi.DomainHash, []*externalapi.DomainHash, error) {
	G = filterNil(G)
	memo := newDAGKnightMemoForG(G)
	memo.restrictToG = true
	return gm.orderDAG(stagingArea, G, memo)
}

func (gm *ghostdagManager) orderDAG(stagingArea *model.StagingArea, G []*externalapi.DomainHash, memo *dagKnightMemo) (*externalapi.DomainHash, []*externalapi.DomainHash, error) {
	// Step 1: Filter out any nil blocks from G to ensure validity
	G = filterNil(G)

	// Step 2: Base case - if G is empty (only genesis), return genesis as tip and ordering
	if len(G) == 0 {
		genesis := model.VirtualGenesisBlockHash
		return genesis, []*externalapi.DomainHash{genesis}, nil
	}

	if mask, ok := memo.maskFor(G); ok {
		if cached, hit := memo.orderDAGMemo[mask]; hit {
			return cached.selectedTip, cached.ordering, nil
		}
	}

	// Step 3: Get the current tips of the DAG from consensus state
	tips := gm.getTipsInG(stagingArea, G)

	// Step 4: For each tip B, recursively compute the ordering of past(B) ∩ G
	// This corresponds to building the chain orders for each tip
	chainParents := make(map[externalapi.DomainHash]*externalapi.DomainHash)
	orders := make(map[externalapi.DomainHash][]*externalapi.DomainHash)

	for _, B := range tips {
		// Compute past(B) ∩ G
		pastB, err := gm.getPast(stagingArea, B, G)
		if err != nil {
			return nil, nil, err
		}
		// Recursive call to order the past
		selectedTip, order, err := gm.orderDAG(stagingArea, pastB, memo)
		if err != nil {
			return nil, nil, err
		}
		chainParents[*B] = selectedTip
		orders[*B] = order
	}

	// Step 5: Initialize P as the set of all tips
	P := make([]*externalapi.DomainHash, len(tips))
	copy(P, tips)

	// Step 6: While |P| > 1, iteratively reduce P to a single element
	for len(P) > 1 {
		// Step 6a: Find the latest common chain ancestor g of all blocks in P
		g, err := gm.latestCommonChainAncestor(stagingArea, P, G, memo)
		if err != nil {
			return nil, nil, err
		}

		// future(g) ∩ G is needed by both step 6b and step 6c.
		futureG, err := gm.getFutureInG(stagingArea, g, G)
		if err != nil {
			return nil, nil, err
		}

		// Step 6b: Partition P into maximal disjoint sets P1, ..., Pn where the LCA of each Pi is in future(g)
		partitions := gm.partitionByLCAFuture(stagingArea, P, futureG, memo)

		// Step 6c: For each partition Pi, calculate its rank using CalculateRank(Pi, future(g))
		minRank := -1
		minRankPartitions := make([][]*externalapi.DomainHash, 0)

		for _, Pi := range partitions {
			ranki, err := gm.calculateRank(stagingArea, Pi, futureG, memo)
			if err != nil {
				return nil, nil, err
			}
			// Collect partitions with minimum rank
			if minRank == -1 || ranki < minRank {
				minRank = ranki
				minRankPartitions = [][]*externalapi.DomainHash{Pi}
			} else if ranki == minRank {
				minRankPartitions = append(minRankPartitions, Pi)
			}
		}

		// Step 6d: If one partition strictly won by rank and actually narrowed P, recurse into it at the
		// deeper LCA; otherwise break the tie among the minimum-rank partitions.
		if len(minRankPartitions) == 1 && len(partitions) > 1 {
			P = minRankPartitions[0]
			continue
		}

		tieBreakPartitions := make([]*externalapi.DomainHash, 0)
		for _, partition := range minRankPartitions {
			tieBreakPartitions = append(tieBreakPartitions, partition...)
		}

		selectedP, err := gm.tieBreaking(stagingArea, futureG, tieBreakPartitions, minRank, memo)
		if err != nil {
			return nil, nil, err
		}
		// Step 6e: Set P to {selectedP}
		P = []*externalapi.DomainHash{selectedP}
	}

	// Step 7: p is the single remaining element in P
	p := P[0]

	// Step 8: Build the final ordering as order_p ∥ p ∥ anticone(p)
	// where anticone(p) is iterated in hash-based bottom-up topological order
	orderP := orders[*p]
	ordering := make([]*externalapi.DomainHash, 0, len(orderP)+1)
	ordering = append(ordering, orderP...)
	ordering = append(ordering, p)

	anticoneP, err := gm.anticoneFor(stagingArea, p, G, memo)
	if err != nil {
		return nil, nil, err
	}

	// Sort anticone in hash-based bottom-up topological order
	// The paper specifies a topological order; we use hash comparison as a proxy
	sort.Slice(anticoneP, func(i, j int) bool {
		return anticoneP[i].Less(anticoneP[j])
	})

	ordering = append(ordering, anticoneP...)

	if mask, ok := memo.maskFor(G); ok {
		memo.orderDAGMemo[mask] = orderDAGResult{
			selectedTip: p,
			ordering:    ordering,
		}
	}

	return p, ordering, nil
}

const maxMemoizedSubDAGBlocks = 256

type subDAGMask [4]uint64

type orderDAGResult struct {
	selectedTip *externalapi.DomainHash
	ordering    []*externalapi.DomainHash
}

type kColouringKey struct {
	mask       subDAGMask
	c          externalapi.DomainHash
	k          int
	freeSearch bool
	hasCond    bool
	cond       externalapi.DomainHash
}

// dagKnightMemo memoizes pure lookups for the duration of ONE top-level DAGKnight call (OrderDAG,
// CalculateRank, TieBreaking or KColouring) and is thrown away when that call returns.
//
// Everything it holds is a function of immutable data read through a single staging area: a
// block's selected parent never changes once its GHOSTDAG data exists, so neither does the latest
// common chain ancestor of two blocks. Sub-DAG masks use exact bit positions in the top-level G
// (up to maxMemoizedSubDAGBlocks), so keys are collision-free and results are identical to
// recomputing them.
type dagKnightMemo struct {
	// restrictToG selects the anticone scope (see anticoneFor). It is set only for the ordering entry points
	// (OrderDAG, TieBreaking), never for CalculateRank or KColouring, which dynamicKForBlock depends on.
	restrictToG     bool
	selectedParents map[externalapi.DomainHash]*externalapi.DomainHash
	lcas            map[[2]externalapi.DomainHash]*externalapi.DomainHash
	indexByHash     map[externalapi.DomainHash]int
	kColouringMemo  map[kColouringKey]KColouringResult
	orderDAGMemo    map[subDAGMask]orderDAGResult
}

func newDAGKnightMemo() *dagKnightMemo {
	return &dagKnightMemo{
		selectedParents: make(map[externalapi.DomainHash]*externalapi.DomainHash),
		lcas:            make(map[[2]externalapi.DomainHash]*externalapi.DomainHash),
	}
}

func newDAGKnightMemoForG(G []*externalapi.DomainHash) *dagKnightMemo {
	memo := newDAGKnightMemo()
	if len(G) == 0 || len(G) > maxMemoizedSubDAGBlocks {
		return memo
	}
	indexByHash := make(map[externalapi.DomainHash]int, len(G))
	for _, h := range G {
		if h == nil {
			continue
		}
		if _, exists := indexByHash[*h]; !exists {
			indexByHash[*h] = len(indexByHash)
		}
	}
	if len(indexByHash) <= maxMemoizedSubDAGBlocks {
		memo.indexByHash = indexByHash
		memo.kColouringMemo = make(map[kColouringKey]KColouringResult)
		memo.orderDAGMemo = make(map[subDAGMask]orderDAGResult)
	}
	return memo
}

func (m *dagKnightMemo) maskFor(G []*externalapi.DomainHash) (subDAGMask, bool) {
	if m.indexByHash == nil {
		return subDAGMask{}, false
	}
	var mask subDAGMask
	for _, h := range G {
		if h == nil {
			continue
		}
		idx, ok := m.indexByHash[*h]
		if !ok {
			return subDAGMask{}, false
		}
		mask[idx>>6] |= 1 << (uint(idx) & 63)
	}
	return mask, true
}

// selectedParent returns the selected parent of block, reading its GHOSTDAG data at most once per memo.
func (gm *ghostdagManager) selectedParent(stagingArea *model.StagingArea, block *externalapi.DomainHash, memo *dagKnightMemo) (*externalapi.DomainHash, error) {
	if block == nil || block.Equal(model.VirtualGenesisBlockHash) {
		return nil, nil
	}
	if selectedParent, ok := memo.selectedParents[*block]; ok {
		return selectedParent, nil
	}
	gd, err := gm.ghostdagDataStore.Get(gm.databaseContext, stagingArea, block, false)
	if err != nil {
		return nil, err
	}
	selectedParent := gd.SelectedParent()
	memo.selectedParents[*block] = selectedParent
	return selectedParent, nil
}

// latestCommonChainAncestor finds the latest common chain ancestor of all blocks in P
// In DAGKnight, this refers to the deepest block that is a chain ancestor of all blocks in P
//
// The result is the first block of P[0]'s selected-parent chain (P[0] itself, its selected parent,
// ... down to the virtual genesis marker) that is also on the selected-parent chain of every other
// block in P. The chains of any two blocks share a suffix once they meet, so that block is the fold
// of the pairwise meeting point over P, and the pairwise meeting point is found by walking both
// chains only down to where they meet - O(fork depth) - instead of materializing both chains all
// the way to genesis, which made every call O(chain length) in database reads while consensus held
// its lock.
func (gm *ghostdagManager) latestCommonChainAncestor(stagingArea *model.StagingArea, P, _ []*externalapi.DomainHash, memo *dagKnightMemo) (*externalapi.DomainHash, error) {
	if len(P) == 0 {
		return nil, errors.New("empty set P")
	}
	if len(P) == 1 {
		return P[0], nil
	}

	lca := P[0]
	for _, block := range P[1:] {
		var err error
		lca, err = gm.chainMeetingPoint(stagingArea, lca, block, memo)
		if err != nil {
			return nil, err
		}
	}
	return lca, nil
}

// chainMeetingPoint returns the first block that lies on both a's and b's selected-parent chains
// (each chain includes the block itself and ends at model.VirtualGenesisBlockHash).
//
// It walks the two chains alternately, one block at a time, remembering what each side has seen, and
// stops at the first block one side steps onto that the other has already seen. That block is the
// meeting point m: every block either walk visits before m is on only its own chain, and every block
// after m is on both chains and is reached by each walk only after m, so m is always the first shared
// block to be seen by both. It does not rely on blue scores or reachability, only on the same
// selected-parent links the old full-chain walk followed.
func (gm *ghostdagManager) chainMeetingPoint(stagingArea *model.StagingArea, a, b *externalapi.DomainHash, memo *dagKnightMemo) (*externalapi.DomainHash, error) {
	if a.Equal(b) {
		return a, nil
	}
	key := [2]externalapi.DomainHash{*a, *b}
	if b.Less(a) {
		key = [2]externalapi.DomainHash{*b, *a}
	}
	if lca, ok := memo.lcas[key]; ok {
		return lca, nil
	}

	seenA := map[externalapi.DomainHash]struct{}{*a: {}}
	seenB := map[externalapi.DomainHash]struct{}{*b: {}}
	x, y := a, b
	var lca *externalapi.DomainHash
	for lca == nil {
		xDone := x == nil || x.Equal(model.VirtualGenesisBlockHash)
		yDone := y == nil || y.Equal(model.VirtualGenesisBlockHash)
		if xDone && yDone {
			// Both chains end at the virtual genesis marker, so the walk that reached it second
			// has already returned it above. Kept only so this loop can never spin.
			lca = model.VirtualGenesisBlockHash
			break
		}
		if !xDone {
			next, err := gm.selectedParent(stagingArea, x, memo)
			if err != nil {
				return nil, err
			}
			x = next
			if x == nil {
				x = model.VirtualGenesisBlockHash
			}
			if _, ok := seenB[*x]; ok {
				lca = x
				break
			}
			seenA[*x] = struct{}{}
		}
		if !yDone {
			next, err := gm.selectedParent(stagingArea, y, memo)
			if err != nil {
				return nil, err
			}
			y = next
			if y == nil {
				y = model.VirtualGenesisBlockHash
			}
			if _, ok := seenA[*y]; ok {
				lca = y
				break
			}
			seenB[*y] = struct{}{}
		}
	}
	memo.lcas[key] = lca
	return lca, nil
}

// partitionByLCAFuture partitions P into maximal disjoint sets where LCA of each set is in future(g)
func (gm *ghostdagManager) partitionByLCAFuture(stagingArea *model.StagingArea, P []*externalapi.DomainHash, futureG []*externalapi.DomainHash, memo *dagKnightMemo) [][]*externalapi.DomainHash {
	futureGSet := make(map[externalapi.DomainHash]struct{}, len(futureG))
	for _, h := range futureG {
		futureGSet[*h] = struct{}{}
	}

	// We will build maximal groups where every pair agrees on the chain after g
	var partitions [][]*externalapi.DomainHash
	used := make(map[externalapi.DomainHash]bool)

	for _, block := range P {
		if used[*block] {
			continue
		}

		group := []*externalapi.DomainHash{block}
		used[*block] = true

		// Try to add every other unused block that agrees with the whole group
		for _, other := range P {
			if used[*other] {
				continue
			}

			// Check if other agrees with ALL blocks already in the group w.r.t. future(g)
			agreesWithGroup := true
			for _, existing := range group {
				if !gm.agreesOnFuture(stagingArea, existing, other, futureGSet, memo) {
					agreesWithGroup = false
					break
				}
			}

			if agreesWithGroup {
				group = append(group, other)
				used[*other] = true
			}
		}

		partitions = append(partitions, group)
	}

	return partitions
}

// Helper: checks if two blocks agree after g (their LCA lies strictly in future(g)).
func (gm *ghostdagManager) agreesOnFuture(stagingArea *model.StagingArea, A, B *externalapi.DomainHash, futureGSet map[externalapi.DomainHash]struct{}, memo *dagKnightMemo) bool {
	// Get latest common chain ancestor
	lca, err := gm.latestCommonChainAncestor(stagingArea, []*externalapi.DomainHash{A, B}, nil, memo)
	if err != nil {
		return false
	}

	// They agree w.r.t. future(g) iff their LCA is strictly in future(g)
	// (meaning they share at least one chain block after g).
	_, inFutureG := futureGSet[*lca]
	return inFutureG
}

// contains checks if slice contains the element
// contains checks if a slice of DomainHash contains a specific element.
// This is a utility function used throughout the DAGKnight algorithms for set membership tests,
// such as checking if a block is in a particular set (e.g., past, future, anticone).
func contains(slice []*externalapi.DomainHash, element *externalapi.DomainHash) bool {
	for _, item := range slice {
		if item.Equal(element) {
			return true
		}
	}
	return false
}

// difference returns the set difference a - b, i.e., elements in a that are not in b.
// This implements the set difference operation used in Algorithm 2 (OrderDAG) and other algorithms
// for computing relative complements, such as finding blocks not in certain sets.
func difference(a, b []*externalapi.DomainHash) []*externalapi.DomainHash {
	setB := make(map[externalapi.DomainHash]struct{})
	for _, h := range b {
		setB[*h] = struct{}{}
	}
	result := make([]*externalapi.DomainHash, 0, len(a))
	for _, item := range a {
		if _, ok := setB[*item]; !ok {
			result = append(result, item)
		}
	}
	return result
}

// intersect returns the intersection of two slices of DomainHash, i.e., elements common to both.
// This implements the set intersection operation used in Algorithm 2 (OrderDAG) and Algorithm 6 (UMCVoting)
// for finding common elements between sets, such as shared past blocks or voting agreements.
func intersect(a, b []*externalapi.DomainHash) []*externalapi.DomainHash {
	setB := make(map[externalapi.DomainHash]struct{})
	for _, h := range b {
		setB[*h] = struct{}{}
	}
	var res []*externalapi.DomainHash
	for _, h := range a {
		if _, ok := setB[*h]; ok {
			res = append(res, h)
		}
	}
	return res
}

// KColouringResult holds the result of a k-colouring computation in Algorithm 5.
// It contains the blue set (blocks coloured blue) and the chain (selected chain blocks).
type KColouringResult struct {
	Blues []*externalapi.DomainHash
	Chain []*externalapi.DomainHash
}

// CalculateRank implements Algorithm 3: Rank calculation procedure from the DAGKnight paper
// This procedure finds the smallest k such that the set P "wins" against its future in G.
// Input: P - a set of blocks in G, G - a block DAG
// Output: The rank of P in G, which is the smallest k where P has a winning k-colouring
func (gm *ghostdagManager) CalculateRank(stagingArea *model.StagingArea, P, G []*externalapi.DomainHash) (int, error) {
	return gm.calculateRank(stagingArea, P, G, newDAGKnightMemoForG(G))
}

func (gm *ghostdagManager) calculateRank(stagingArea *model.StagingArea, P, G []*externalapi.DomainHash, memo *dagKnightMemo) (int, error) {
	// Step 1: Filter out any nil blocks from P
	validP := make([]*externalapi.DomainHash, 0, len(P))
	for _, p := range P {
		if p != nil {
			validP = append(validP, p)
		}
	}
	P = validP
	if len(P) == 0 {
		return 0, errors.New("CalculateRank: no valid blocks in P")
	}
	// Sample representatives deterministically (paper allows sampling for efficiency)
	// Sort by hash string (lex order) → consistent across runs
	reps := make([]*externalapi.DomainHash, len(P))
	copy(reps, P)

	sort.Slice(reps, func(i, j int) bool {
		return reps[i].Less(reps[j])
	})

	// Step 2: For k = 0, 1, 2, 4, 6, ... until a winning k is found
	currentVote := -1
	votePassed := false

	k := 0
	for {
		// Step 3: For each block r in P
		for _, r := range reps {
			// Step 3a: Compute the k-colouring Ck of past_G(r)
			res, err := gm.kColouring(stagingArea, r, G, k, false, nil, memo)
			if err != nil {
				return 0, err
			}
			Ck := res.Blues

			// Step 3b: Compute future_G(r)
			futureR, err := gm.getFuture(stagingArea, r, G)
			if err != nil {
				return 0, err
			}

			// Step 3c: Compute G \ future_G(r)
			GMinusFutureR := difference(G, futureR)

			// Step 3d: g(k) = k
			var gk int = k

			// Step 3e: Run UMC voting on (G \ future_G(r), Ck, g(k))
			vote, err := gm.UMCVoting(stagingArea, GMinusFutureR, Ck, gk)
			if err != nil {
				return 0, err
			}

			// Step 3f: If vote > 0, set currentVote to k
			if vote > 0 {
				currentVote = k
				votePassed = true
				break
			}
		}
		if votePassed {
			break
		}
		// Increment: +1 for k=0,1; +2 for k>=2
		if k < 2 {
			k++
		} else {
			k += 2
		}
	}
	if currentVote >= 4 {
		k := currentVote - 1
		// Step 3 again: For backtracking one block r in P
		for _, r := range P {
			// Step 3a: Compute the k-colouring Ck of past_G(r)
			res, err := gm.kColouring(stagingArea, r, G, k, false, nil, memo)
			if err != nil {
				return 0, err
			}
			Ck := res.Blues

			// Step 3b: Compute future_G(r)
			futureR, err := gm.getFuture(stagingArea, r, G)
			if err != nil {
				return 0, err
			}

			// Step 3c: Compute G \ future_G(r)
			GMinusFutureR := difference(G, futureR)

			// Step 3d: g(k) = k
			var gk int = k

			// Step 3e: Run UMC voting on (G \ future_G(r), Ck, g(k))
			vote, err := gm.UMCVoting(stagingArea, GMinusFutureR, Ck, gk)
			if err != nil {
				return 0, err
			}

			// Step 3f: If vote > 0, set currentVote to k
			if vote > 0 {
				currentVote = k
				break
			}
		}
	}
	if currentVote < 0 {
		return 0, errors.New("Vote did not pass for unknown reason.")
	}
	return currentVote, nil
}

// TieBreaking implements Algorithm 4: Rank tie-breaking procedure from the DAGKnight paper
// This procedure breaks ties between tips with the same rank by finding which tip has the "best" relationship
// with the global k-colouring of the DAG.
// Input: G - a block DAG, Ps - list of tips P1, ..., Pm with the same rank k
// Output: The winning tip Pi among Ps
func (gm *ghostdagManager) TieBreaking(stagingArea *model.StagingArea, G []*externalapi.DomainHash, Ps []*externalapi.DomainHash, k int) (*externalapi.DomainHash, error) {
	memo := newDAGKnightMemoForG(G)
	memo.restrictToG = true
	return gm.tieBreaking(stagingArea, G, Ps, k, memo)
}

func (gm *ghostdagManager) tieBreaking(stagingArea *model.StagingArea, G []*externalapi.DomainHash, Ps []*externalapi.DomainHash, k int, memo *dagKnightMemo) (*externalapi.DomainHash, error) {
	Ps = filterNil(Ps)
	if len(Ps) == 0 {
		return nil, errors.New("no tips")
	}
	if len(Ps) == 1 {
		return Ps[0], nil // trivial case
	}

	// Global k-colouring over G (from the tips of G, not VirtualGenesisBlockHash)
	F, err := gm.kColouringOfDAG(stagingArea, G, k, true, nil, memo)
	if err != nil {
		return nil, err
	}

	// anticone_G(B) depends only on B and G, and G is fixed for this whole call, yet the loop below
	// asks for it once per (Pi, kp, B). Compute each one once.
	anticones := make(map[externalapi.DomainHash][]*externalapi.DomainHash)
	anticoneOf := func(B *externalapi.DomainHash) []*externalapi.DomainHash {
		if anticone, ok := anticones[*B]; ok {
			return anticone
		}
		anticone, _ := gm.anticoneFor(stagingArea, B, G, memo)
		anticones[*B] = anticone
		return anticone
	}

	startKp := max(1, k/2)
	if k == 0 {
		startKp = 0
	}

	bestIdx := 0
	var bestHasMaxB bool
	var bestMaxB *externalapi.DomainHash
	var bestPi *externalapi.DomainHash

	for i, Pi := range Ps {
		Ci := make(map[externalapi.DomainHash]struct{})

		for kp := startKp; kp <= k; kp++ {
			res, err := gm.kColouringOfDAG(stagingArea, G, kp, false, Pi, memo)
			if err != nil {
				return nil, err
			}
			chain := res.Chain

			for _, B := range F.Blues {
				anticoneB := anticoneOf(B)
				overlap := len(intersect(anticoneB, chain))
				if (kp == 0 && overlap > 0) || (kp > 0 && overlap >= kp) {
					Ci[*B] = struct{}{}
				}
			}
		}

		hasMaxB := len(Ci) > 0
		var maxB *externalapi.DomainHash
		if hasMaxB {
			for b := range Ci {
				bb := b
				if maxB == nil || maxB.Less(&bb) {
					maxB = &bb
				}
			}
		}

		if tieBreakBetter(hasMaxB, maxB, Pi, bestHasMaxB, bestMaxB, bestPi) {
			bestHasMaxB = hasMaxB
			bestMaxB = maxB
			bestPi = Pi
			bestIdx = i
		}
	}

	return Ps[bestIdx], nil
}

// tieBreakBetter reports whether candidate (hasMaxB, maxB, pi) outranks the current best in
// Algorithm 4 tie-breaking: an empty Ci beats a non-empty Ci, then smaller maxB, then smaller Pi.
func tieBreakBetter(hasMaxB bool, maxB, pi *externalapi.DomainHash,
	bestHasMaxB bool, bestMaxB, bestPi *externalapi.DomainHash,
) bool {
	if bestPi == nil {
		return true
	}
	if hasMaxB != bestHasMaxB {
		return !hasMaxB
	}
	if hasMaxB && !maxB.Equal(bestMaxB) {
		return maxB.Less(bestMaxB)
	}
	return pi.Less(bestPi)
}

// kColouringOfDAG computes the k-colouring over a DAG G as seen from a virtual top whose parents
// are tips(G), so Algorithm 4 (TieBreaking) evaluates real blues and chains within G.
func (gm *ghostdagManager) kColouringOfDAG(stagingArea *model.StagingArea, G []*externalapi.DomainHash, k int, freeSearch bool, conditioning *externalapi.DomainHash, memo *dagKnightMemo) (KColouringResult, error) {
	G = filterNil(G)
	if len(G) == 0 {
		return KColouringResult{}, nil
	}
	tips := gm.getTipsInG(stagingArea, G)
	if len(tips) == 0 {
		return KColouringResult{}, nil
	}

	type parentResult struct {
		blues []*externalapi.DomainHash
		chain []*externalapi.DomainHash
	}
	parentResults := make(map[externalapi.DomainHash]parentResult, len(tips))
	P := make([]*externalapi.DomainHash, 0, len(tips))

	for _, B := range tips {
		agrees := true
		if !freeSearch && conditioning != nil {
			var err error
			agrees, err = gm.agrees(stagingArea, B, conditioning, nil, memo)
			if err != nil {
				return KColouringResult{}, err
			}
		}
		if agrees || freeSearch {
			pastB, err := gm.getPast(stagingArea, B, G)
			if err != nil {
				return KColouringResult{}, err
			}
			nextFreeSearch := freeSearch || !agrees
			res, err := gm.kColouring(stagingArea, B, pastB, k, nextFreeSearch, conditioning, memo)
			if err != nil {
				return KColouringResult{}, err
			}
			parentResults[*B] = parentResult{blues: res.Blues, chain: res.Chain}
			P = append(P, B)
		}
	}

	if len(P) == 0 {
		return KColouringResult{}, nil
	}

	Bmax := P[0]
	maxBlues := len(parentResults[*Bmax].blues)
	for _, b := range P[1:] {
		if len(parentResults[*b].blues) > maxBlues || (len(parentResults[*b].blues) == maxBlues && Bmax.Less(b)) {
			Bmax = b
			maxBlues = len(parentResults[*b].blues)
		}
	}

	bluesG := make([]*externalapi.DomainHash, 0, len(parentResults[*Bmax].blues)+1)
	bluesG = append(bluesG, parentResults[*Bmax].blues...)
	bluesG = append(bluesG, Bmax)

	chainG := make([]*externalapi.DomainHash, 0, len(parentResults[*Bmax].chain)+1)
	chainG = append(chainG, parentResults[*Bmax].chain...)
	chainG = append(chainG, Bmax)

	anticone, err := gm.anticoneFor(stagingArea, Bmax, G, memo)
	if err != nil {
		return KColouringResult{}, err
	}
	sort.Slice(anticone, func(i, j int) bool {
		return anticone[i].Less(anticone[j])
	})

	for _, B := range anticone {
		anticoneB, err := gm.anticoneFor(stagingArea, B, G, memo)
		if err != nil {
			return KColouringResult{}, err
		}
		if len(intersect(chainG, anticoneB)) <= k && len(intersect(bluesG, anticone)) < k {
			bluesG = append(bluesG, B)
		}
	}

	return KColouringResult{Blues: bluesG, Chain: chainG}, nil
}

// KColouring implements Algorithm 5: k-colouring algorithm from the DAGKnight paper
// This algorithm computes a k-colouring of the past of C and a k-chain within that past.
// Input: C - a block in G, G - a block DAG, k - non-negative integer, freeSearch - boolean flag,
//
//	conditioning - optional block for agrees conditioning
//
// Output: (Blues, Chain) where Blues is the k-colouring of past_G(C), Chain is the k-chain
func (gm *ghostdagManager) KColouring(stagingArea *model.StagingArea, C *externalapi.DomainHash, G []*externalapi.DomainHash, k int, freeSearch bool, conditioning *externalapi.DomainHash) (KColouringResult, error) {
	G = filterNil(G)
	return gm.kColouring(stagingArea, C, G, k, freeSearch, conditioning, newDAGKnightMemoForG(G))
}

func (gm *ghostdagManager) kColouring(stagingArea *model.StagingArea, C *externalapi.DomainHash, G []*externalapi.DomainHash, k int, freeSearch bool, conditioning *externalapi.DomainHash, memo *dagKnightMemo) (KColouringResult, error) {
	if C == nil || C.Equal(model.VirtualGenesisBlockHash) {
		return KColouringResult{Blues: []*externalapi.DomainHash{}, Chain: []*externalapi.DomainHash{}}, nil
	}

	var cacheKey kColouringKey
	var canCache bool
	if mask, ok := memo.maskFor(G); ok {
		cacheKey = kColouringKey{
			mask:       mask,
			c:          *C,
			k:          k,
			freeSearch: freeSearch,
			hasCond:    conditioning != nil,
		}
		if conditioning != nil {
			cacheKey.cond = *conditioning
		}
		canCache = true
		if cached, hit := memo.kColouringMemo[cacheKey]; hit {
			return cached, nil
		}
	}

	// Step 1: Compute past_G(C)
	pastC, err := gm.getPast(stagingArea, C, G)
	if err != nil {
		return KColouringResult{}, err
	}
	if len(pastC) == 0 {
		res := KColouringResult{Blues: []*externalapi.DomainHash{}, Chain: []*externalapi.DomainHash{}}
		if canCache {
			memo.kColouringMemo[cacheKey] = res
		}
		return res, nil
	}

	// Step 2: Initialize P as the set of parents of C that satisfy the conditions
	P := make([]*externalapi.DomainHash, 0)
	type parentResult struct {
		blues []*externalapi.DomainHash
		chain []*externalapi.DomainHash
	}
	parentResults := make(map[externalapi.DomainHash]parentResult)

	parents, err := gm.dagTopologyManager.Parents(stagingArea, C)
	if err != nil {
		return KColouringResult{}, err
	}
	// On the ordering path the colouring describes the window G alone, so a parent outside G can enter neither the
	// blues nor the chain. The rank path keeps every parent: CalculateRank's result is consensus (see anticoneFor).
	var inG map[externalapi.DomainHash]struct{}
	if memo.restrictToG {
		inG = make(map[externalapi.DomainHash]struct{}, len(G))
		for _, block := range G {
			inG[*block] = struct{}{}
		}
	}

	for _, B := range parents {
		if inG != nil {
			if _, ok := inG[*B]; !ok {
				continue
			}
		}
		// Step 2a: Compute past_G(B)
		pastB, err := gm.getPast(stagingArea, B, G)
		if err != nil {
			return KColouringResult{}, err
		}
		// Note: past(B) ∩ G = pastB since pastB ⊆ G

		// Step 2b: Check if B agrees with C (with conditioning)
		agrees, err := gm.agrees(stagingArea, B, C, conditioning, memo)
		if err != nil {
			return KColouringResult{}, err
		}

		// Step 2c: Get rank of C
		rankC, err := gm.rank(stagingArea, C)
		if err != nil {
			return KColouringResult{}, err
		}

		// Step 2d: If B agrees with C, or freeSearch is true, or k > rank(C)
		if agrees || freeSearch || k > rankC {
			nextFreeSearch := freeSearch || !agrees
			res, err := gm.kColouring(stagingArea, B, pastB, k, nextFreeSearch, conditioning, memo)
			if err != nil {
				return KColouringResult{}, err
			}
			parentResults[*B] = parentResult{blues: res.Blues, chain: res.Chain}
			P = append(P, B)
		}
	}

	// Step 3: If P is empty, return empty colouring
	if len(P) == 0 {
		res := KColouringResult{Blues: []*externalapi.DomainHash{}, Chain: []*externalapi.DomainHash{}}
		if canCache {
			memo.kColouringMemo[cacheKey] = res
		}
		return res, nil
	}

	// Step 4: Find Bmax = argmax_{B∈P} |blues_B|, break ties by largest hash
	Bmax := P[0]
	maxBlues := len(parentResults[*Bmax].blues)
	for _, b := range P[1:] {
		if len(parentResults[*b].blues) > maxBlues || (len(parentResults[*b].blues) == maxBlues && Bmax.Less(b)) {
			Bmax = b
			maxBlues = len(parentResults[*b].blues)
		}
	}

	// Step 5: Initialize blues_G = blues_{Bmax} ∪ {Bmax}, chain_G = chain_{Bmax} ∪ {Bmax}
	bluesG := make([]*externalapi.DomainHash, 0, len(parentResults[*Bmax].blues)+1)
	bluesG = append(bluesG, parentResults[*Bmax].blues...)
	bluesG = append(bluesG, Bmax)

	chainG := make([]*externalapi.DomainHash, 0, len(parentResults[*Bmax].chain)+1)
	chainG = append(chainG, parentResults[*Bmax].chain...)
	chainG = append(chainG, Bmax)

	// Step 6: Compute anticone of Bmax in G
	anticone, err := gm.anticoneFor(stagingArea, Bmax, G, memo)
	if err != nil {
		return KColouringResult{}, err
	}

	// Step 7: Sort anticone in topological order (using hash order as proxy)
	sort.Slice(anticone, func(i, j int) bool {
		return anticone[i].Less(anticone[j])
	})

	// Step 8: For each B in anticone of Bmax (in order)
	for _, B := range anticone {
		// Compute anticone of B in G
		anticoneB, err := gm.anticoneFor(stagingArea, B, G, memo)
		if err != nil {
			return KColouringResult{}, err
		}

		// Check condition: |chain_G ∩ anticone_G(B)| ≤ k
		if len(intersect(chainG, anticoneB)) <= k {
			// Check condition: |blues_G ∩ anticone_G(Bmax)| < k
			// anticone_G(Bmax) is exactly the set computed in step 6 (sorting it does not change the
			// size of an intersection with it), so it is reused rather than recomputed per B.
			if len(intersect(bluesG, anticone)) < k {
				// Add B to blues_G
				bluesG = append(bluesG, B)
			}
		}
	}

	// Step 9: Return (blues_G, chain_G)
	res := KColouringResult{Blues: bluesG, Chain: chainG}
	if canCache {
		memo.kColouringMemo[cacheKey] = res
	}
	return res, nil
}

// UMCVoting implements Algorithm 6: UMC cascade voting procedure from the DAGKnight paper
// This recursive voting procedure determines if a set U "wins" against the deficit in G.
// Input: G - a block DAG, U ⊆ G (typically a k-colouring), e - deficit threshold (gk in the paper)
// Output: vote ∈ {-1, 1} where 1 means U wins, -1 means U loses
func (gm *ghostdagManager) UMCVoting(stagingArea *model.StagingArea, G, U []*externalapi.DomainHash, e int) (int, error) {
	key := makeUMCVotingKey(G, U, e)
	if value, ok := gm.umcVotingCache.Get(&key); ok {
		return value, nil
	}
	// Step 1: Initialize vote accumulator v = 0
	v := 0

	// Step 2: For each block b in U
	for _, b := range U {
		// Step 2a: Compute future_G(b)
		futureB, err := gm.getFuture(stagingArea, b, G)
		if err != nil {
			return 0, err
		}

		// Step 2b: Compute U ∩ future_G(b)
		uFuture := intersect(U, futureB)

		// Step 2c: Recursively call UMCVoting on (future_G(b), U ∩ future_G(b), e)
		vote, err := gm.UMCVoting(stagingArea, futureB, uFuture, e)
		if err != nil {
			return 0, err
		}

		// Step 2d: Accumulate the vote
		v += vote
	}

	// Step 3: Compute |G| - |U|
	gMinusU := len(G) - len(U)

	// Step 4: If v - (|G| - |U|) + e >= 0, return 1 (win), else return -1 (lose)
	var result int
	if v-gMinusU+e >= 0 {
		result = 1
	} else {
		result = -1
	}
	gm.umcVotingCache.Add(&key, result)
	return result, nil
}

// getFutureInG returns all blocks in G that lie strictly in future(block), including blocks in a
// top-windowed G whose path from block passes through ancestors outside G.
func (gm *ghostdagManager) getFutureInG(stagingArea *model.StagingArea, block *externalapi.DomainHash, G []*externalapi.DomainHash) ([]*externalapi.DomainHash, error) {
	if block == nil || block.Equal(model.VirtualGenesisBlockHash) {
		result := make([]*externalapi.DomainHash, len(G))
		copy(result, G)
		return result, nil
	}
	future := make([]*externalapi.DomainHash, 0, len(G))
	for _, g := range G {
		if g == nil || g.Equal(block) {
			continue
		}
		isDescendant, err := gm.dagTopologyManager.IsAncestorOf(stagingArea, block, g)
		if err != nil {
			return nil, err
		}
		if isDescendant {
			future = append(future, g)
		}
	}
	return future, nil
}

// getFuture returns all blocks in the future of the given block (all descendants) within G.
// This is computed by BFS traversal using the Children method, filtered to G.
// Used in CalculateRank and UMCVoting to compute future sets.
func (gm *ghostdagManager) getFuture(stagingArea *model.StagingArea, block *externalapi.DomainHash, G []*externalapi.DomainHash) ([]*externalapi.DomainHash, error) {
	// Create a set for fast lookup of G
	gSet := make(map[externalapi.DomainHash]struct{})
	for _, g := range G {
		gSet[*g] = struct{}{}
	}

	visited := make(map[externalapi.DomainHash]struct{})
	queue := []*externalapi.DomainHash{block}
	visited[*block] = struct{}{}
	var future []*externalapi.DomainHash

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if !current.Equal(block) {
			future = append(future, current)
		}

		children, err := gm.dagTopologyManager.Children(stagingArea, current)
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			if _, inG := gSet[*child]; inG {
				if _, ok := visited[*child]; !ok {
					visited[*child] = struct{}{}
					queue = append(queue, child)
				}
			}
		}
	}
	return future, nil
}

// agrees checks if B agrees with C based on selected parent, with optional conditioning
// Used in KColouring to determine parent relationships.
// If conditioning is provided, recursively checks agreement with the conditioning block.
func (gm *ghostdagManager) agrees(stagingArea *model.StagingArea, B, C *externalapi.DomainHash, conditioning *externalapi.DomainHash, memo *dagKnightMemo) (bool, error) {
	if B.Equal(C) {
		return true, nil
	}

	lca, err := gm.latestCommonChainAncestor(stagingArea, []*externalapi.DomainHash{B, C}, nil, memo)
	if err != nil {
		return false, err
	}

	if conditioning != nil {
		// Avoid deep recursion with simple check
		condLCA, _ := gm.latestCommonChainAncestor(stagingArea, []*externalapi.DomainHash{B, conditioning}, nil, memo)
		if !lca.Equal(condLCA) { // stricter chain-descendant check
			return false, nil
		}
	}

	gdB, errB := gm.ghostdagDataStore.Get(gm.databaseContext, stagingArea, B, false)
	gdC, errC := gm.ghostdagDataStore.Get(gm.databaseContext, stagingArea, C, false)
	if errB != nil || errC != nil || gdB == nil || gdC == nil {
		return false, nil
	}

	// Core of Def 3: LCA should be chain-descendant (no split after relevant point)
	return gdB.SelectedParent().Equal(gdC.SelectedParent()) || lca.Equal(gdB.SelectedParent()) || lca.Equal(gdC.SelectedParent()), nil
}

// rank returns the blue score of C as rank
// Used in KColouring to determine if freeSearch should be enabled.
// In DAGKnight, rank is the blue score, which indicates the "strength" of a block.
func (gm *ghostdagManager) rank(stagingArea *model.StagingArea, C *externalapi.DomainHash) (int, error) {
	gd, err := gm.ghostdagDataStore.Get(gm.databaseContext, stagingArea, C, false)
	if err != nil {
		return 0, err
	}
	return int(gd.BlueScore()), nil
}

// getPast returns all ancestors of block that are in G
// Used extensively in DAGKnight algorithms to compute past sets.
func (gm *ghostdagManager) getPast(stagingArea *model.StagingArea, block *externalapi.DomainHash, G []*externalapi.DomainHash) ([]*externalapi.DomainHash, error) {
	// Create a set for G for fast lookup
	gSet := make(map[externalapi.DomainHash]struct{})
	for _, g := range G {
		gSet[*g] = struct{}{}
	}

	visited := make(map[externalapi.DomainHash]struct{})
	queue := []*externalapi.DomainHash{block}
	visited[*block] = struct{}{}
	var past []*externalapi.DomainHash

	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if !current.Equal(block) {
			past = append(past, current)
		}

		parents, err := gm.dagTopologyManager.Parents(stagingArea, current)
		if err != nil {
			return nil, err
		}
		for _, parent := range parents {
			if _, inG := gSet[*parent]; inG {
				if _, ok := visited[*parent]; ok {
					continue
				}
				visited[*parent] = struct{}{}
				queue = append(queue, parent)
			}
		}
	}
	return past, nil
}

// anticoneFor returns the anticone of block for the procedure memo belongs to. The ordering entry points (OrderDAG,
// TieBreaking) use getAnticoneInG, restricted to G, so a window of the DAG is ordered by what is in it. CalculateRank
// and KColouring keep getAnticone's scope unchanged: from block version 6 dynamicKForBlock colours every block with
// K = CalculateRank(parents, parents), and before ParentsIncestVersion a parent may be an ancestor of another parent,
// where the two scopes give different ranks. Changing the rank there would change blue scores and split the network.
func (gm *ghostdagManager) anticoneFor(stagingArea *model.StagingArea, block *externalapi.DomainHash,
	G []*externalapi.DomainHash, memo *dagKnightMemo,
) ([]*externalapi.DomainHash, error) {
	if memo != nil && memo.restrictToG {
		return gm.getAnticoneInG(stagingArea, block, G)
	}
	return gm.getAnticone(stagingArea, block, G)
}

// getAnticone returns the anticone of block as dagTraversalManager.AnticoneFromBlocks computes it from G. Its scope is
// part of consensus through CalculateRank (see anticoneFor); do not change it.
func (gm *ghostdagManager) getAnticone(stagingArea *model.StagingArea, block *externalapi.DomainHash, G []*externalapi.DomainHash) ([]*externalapi.DomainHash, error) {
	result, err := gm.dagTraversalManager.AnticoneFromBlocks(stagingArea, G, block, 0)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// getAnticoneInG returns the blocks of G that are in the anticone of block, and nothing outside G. Used only on the
// ordering path (see anticoneFor).
func (gm *ghostdagManager) getAnticoneInG(stagingArea *model.StagingArea, block *externalapi.DomainHash, G []*externalapi.DomainHash) ([]*externalapi.DomainHash, error) {
	anticone := make([]*externalapi.DomainHash, 0)
	for _, candidate := range G {
		if candidate == nil || candidate.Equal(block) {
			continue
		}
		candidateIsAncestor, err := gm.dagTopologyManager.IsAncestorOf(stagingArea, candidate, block)
		if err != nil {
			return nil, err
		}
		if candidateIsAncestor {
			continue
		}
		blockIsAncestor, err := gm.dagTopologyManager.IsAncestorOf(stagingArea, block, candidate)
		if err != nil {
			return nil, err
		}
		if !blockIsAncestor {
			anticone = append(anticone, candidate)
		}
	}
	return anticone, nil
}
