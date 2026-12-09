package ghostdagmanager

import (
	"encoding/binary"
	"fmt"
	"math/big"
	"math/rand"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/utils/lrucache"
	"github.com/pkg/errors"
)

// dkTestDAG is an in-memory block DAG with GHOSTDAG-shaped data (a selected parent per block and a
// blue score that grows along every parent edge), serving as the GHOSTDAG data store, the DAG
// topology manager and the DAG traversal manager for the DAGKnight equivalence tests. Only the
// methods DAGKnight uses are implemented; the embedded interfaces make any other call panic.
type dkTestDAG struct {
	model.GHOSTDAGDataStore
	model.DAGTopologyManager
	model.DAGTraversalManager

	genesis  *externalapi.DomainHash
	blocks   []*externalapi.DomainHash
	parents  map[externalapi.DomainHash][]*externalapi.DomainHash
	children map[externalapi.DomainHash][]*externalapi.DomainHash
	gd       map[externalapi.DomainHash]*externalapi.BlockGHOSTDAGData
	rng      *rand.Rand
	nextID   uint64

	gets int
}

func newDKTestDAG(seed int64) *dkTestDAG {
	d := &dkTestDAG{
		parents:  make(map[externalapi.DomainHash][]*externalapi.DomainHash),
		children: make(map[externalapi.DomainHash][]*externalapi.DomainHash),
		gd:       make(map[externalapi.DomainHash]*externalapi.BlockGHOSTDAGData),
		rng:      rand.New(rand.NewSource(seed)),
	}
	d.genesis = d.newHash()
	d.gd[*d.genesis] = externalapi.NewBlockGHOSTDAGData(0, big.NewInt(0), model.VirtualGenesisBlockHash, nil, nil, nil, 0)
	d.blocks = append(d.blocks, d.genesis)
	return d
}

// newHash returns a unique hash with random leading bytes, so hash order (used for tie-breaks all
// over DAGKnight) is unrelated to creation order.
func (d *dkTestDAG) newHash() *externalapi.DomainHash {
	var b [externalapi.DomainHashSize]byte
	d.rng.Read(b[:24])
	d.nextID++
	binary.BigEndian.PutUint64(b[24:], d.nextID)
	return externalapi.NewDomainHashFromByteArray(&b)
}

func (d *dkTestDAG) blueScore(h *externalapi.DomainHash) uint64 { return d.gd[*h].BlueScore() }

// addBlock adds a block with the given (antichain) parents. Its selected parent is the parent with
// the highest blue score, ties going to the larger hash, and its blue score exceeds every parent's.
func (d *dkTestDAG) addBlock(parents ...*externalapi.DomainHash) *externalapi.DomainHash {
	h := d.newHash()
	selected := parents[0]
	for _, p := range parents[1:] {
		if d.blueScore(p) > d.blueScore(selected) || (d.blueScore(p) == d.blueScore(selected) && selected.Less(p)) {
			selected = p
		}
	}
	score := d.blueScore(selected) + uint64(len(parents))
	d.gd[*h] = externalapi.NewBlockGHOSTDAGData(score, big.NewInt(int64(score)), selected, nil, nil, nil, 0)
	d.parents[*h] = append([]*externalapi.DomainHash(nil), parents...)
	for _, p := range parents {
		d.children[*p] = append(d.children[*p], h)
	}
	d.blocks = append(d.blocks, h)
	return h
}

func (d *dkTestDAG) tips() []*externalapi.DomainHash {
	var tips []*externalapi.DomainHash
	for _, b := range d.blocks {
		if len(d.children[*b]) == 0 {
			tips = append(tips, b)
		}
	}
	return tips
}

// --- model.GHOSTDAGDataStore

func (d *dkTestDAG) Get(_ model.DBReader, _ *model.StagingArea, h *externalapi.DomainHash, _ bool) (*externalapi.BlockGHOSTDAGData, error) {
	d.gets++
	gd, ok := d.gd[*h]
	if !ok {
		return nil, errors.Errorf("no GHOSTDAG data for %s", h)
	}
	return gd, nil
}

// --- model.DAGTopologyManager

func (d *dkTestDAG) Parents(_ *model.StagingArea, h *externalapi.DomainHash) ([]*externalapi.DomainHash, error) {
	return d.parents[*h], nil
}

func (d *dkTestDAG) Children(_ *model.StagingArea, h *externalapi.DomainHash) ([]*externalapi.DomainHash, error) {
	return d.children[*h], nil
}

// IsAncestorOf is reflexive, like the reachability-backed original. Blue scores grow along every
// parent edge here, so the search below b never needs to go under a's blue score.
func (d *dkTestDAG) IsAncestorOf(_ *model.StagingArea, a, b *externalapi.DomainHash) (bool, error) {
	return d.isAncestorOf(a, b), nil
}

func (d *dkTestDAG) isAncestorOf(a, b *externalapi.DomainHash) bool {
	if a.Equal(b) {
		return true
	}
	if _, ok := d.gd[*a]; !ok {
		return false
	}
	if _, ok := d.gd[*b]; !ok {
		return false
	}
	floor := d.blueScore(a)
	visited := map[externalapi.DomainHash]struct{}{*b: {}}
	stack := []*externalapi.DomainHash{b}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, p := range d.parents[*cur] {
			if p.Equal(a) {
				return true
			}
			if _, ok := visited[*p]; ok || d.blueScore(p) <= floor {
				continue
			}
			visited[*p] = struct{}{}
			stack = append(stack, p)
		}
	}
	return false
}

// --- model.DAGTraversalManager: the same traversal as dagTraversalManager.AnticoneFromBlocks.

func (d *dkTestDAG) AnticoneFromBlocks(_ *model.StagingArea, tips []*externalapi.DomainHash, blockHash *externalapi.DomainHash, _ uint64) ([]*externalapi.DomainHash, error) {
	anticone := []*externalapi.DomainHash{}
	queue := append([]*externalapi.DomainHash(nil), tips...)
	visited := make(map[externalapi.DomainHash]struct{})
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if _, ok := visited[*current]; ok {
			continue
		}
		visited[*current] = struct{}{}
		if d.isAncestorOf(current, blockHash) {
			continue
		}
		if !d.isAncestorOf(blockHash, current) {
			anticone = append(anticone, current)
		}
		queue = append(queue, d.parents[*current]...)
	}
	return anticone, nil
}

func (d *dkTestDAG) manager() *ghostdagManager {
	return &ghostdagManager{
		dagTopologyManager:  d,
		dagTraversalManager: d,
		ghostdagDataStore:   d,
		umcVotingCache:      lrucache.New[int](500, true),
	}
}

type dkDAGShape struct {
	chainLen     int     // blocks on the common chain below the forks
	branches     int     // forks grown off the recent part of the DAG
	maxDepth     int     // longest fork, in blocks
	window       int     // how far back from the newest blocks a fork may start
	mergePercent int     // chance that a fork block also merges another block
	nested       float64 // chance a fork starts off another fork rather than the common chain
}

// randomDKDAG builds a long common chain and then grows forks off its most recent blocks (or off
// earlier forks), optionally merging across forks, which leaves many tips that share long
// selected-parent chains but split at varying depths.
func randomDKDAG(seed int64, s dkDAGShape) *dkTestDAG {
	d := newDKTestDAG(seed)
	chain := []*externalapi.DomainHash{d.genesis}
	for i := 0; i < s.chainLen; i++ {
		chain = append(chain, d.addBlock(chain[len(chain)-1]))
	}
	recent := append([]*externalapi.DomainHash(nil), chain[max(0, len(chain)-s.window):]...)
	for b := 0; b < s.branches; b++ {
		base := recent[d.rng.Intn(len(recent))]
		if d.rng.Float64() >= s.nested {
			base = chain[len(chain)-1-d.rng.Intn(min(s.window, len(chain)))]
		}
		cur := base
		depth := 1 + d.rng.Intn(s.maxDepth)
		for i := 0; i < depth; i++ {
			parents := []*externalapi.DomainHash{cur}
			if d.rng.Intn(100) < s.mergePercent {
				other := recent[d.rng.Intn(len(recent))]
				if !d.isAncestorOf(other, cur) && !d.isAncestorOf(cur, other) {
					parents = append(parents, other)
				}
			}
			cur = d.addBlock(parents...)
			recent = append(recent, cur)
		}
	}
	return d
}

func hashesEqual(a, b []*externalapi.DomainHash) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].Equal(b[i]) {
			return false
		}
	}
	return true
}

func errorsMatch(a, b error) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	return a == nil || a.Error() == b.Error()
}

func randomSubset(rng *rand.Rand, from []*externalapi.DomainHash, n int) []*externalapi.DomainHash {
	idx := rng.Perm(len(from))
	out := make([]*externalapi.DomainHash, 0, n)
	for _, i := range idx[:min(n, len(from))] {
		out = append(out, from[i])
	}
	return out
}

// TestDAGKnightLCAMatchesLegacy pins the O(fork depth) latestCommonChainAncestor optimization
// against the legacy full-chain walk across random multi-branch DAGs.
func TestDAGKnightLCAMatchesLegacy(t *testing.T) {
	const cases = 400
	for seed := int64(1); seed <= cases; seed++ {
		rng := rand.New(rand.NewSource(seed * 7919))
		shape := dkDAGShape{
			chainLen:     5 + rng.Intn(300),
			branches:     1 + rng.Intn(40),
			maxDepth:     1 + rng.Intn(60),
			window:       1 + rng.Intn(80),
			mergePercent: rng.Intn(50),
			nested:       rng.Float64(),
		}
		d := randomDKDAG(seed, shape)
		newGM, oldGM := d.manager(), d.manager()

		for i := 0; i < 30; i++ {
			P := randomSubset(rng, d.blocks, 1+rng.Intn(6))
			newLCA, newErr := newGM.latestCommonChainAncestor(nil, P, nil, newDAGKnightMemo())
			oldLCA, oldErr := oldGM.legacylatestCommonChainAncestor(nil, P, nil)
			if !errorsMatch(newErr, oldErr) || !newLCA.Equal(oldLCA) {
				t.Fatalf("seed %d: LCA(%v) = %s (%v), legacy %s (%v)", seed, P, newLCA, newErr, oldLCA, oldErr)
			}
		}
	}
}

// TestOrderDAGSubDAGPicksHeavierBranchOverSmallerHashShorterBranch verifies that OrderDAG over a
// sub-DAG separates competing branches at their common ancestor g, ranks them by adaptive k/UMC
// voting, and selects the heavier/longer branch even when the shorter branch has a smaller hash.
func TestOrderDAGSubDAGPicksHeavierBranchOverSmallerHashShorterBranch(t *testing.T) {
	for seed := int64(1); seed <= 25; seed++ {
		d := newDKTestDAG(seed)
		g := d.addBlock(d.genesis)

		// Build a 6-block heavier branch above g.
		heavier := make([]*externalapi.DomainHash, 0, 6)
		cur := g
		for i := 0; i < 6; i++ {
			cur = d.addBlock(cur)
			heavier = append(heavier, cur)
		}
		heavierTip := heavier[len(heavier)-1]

		// Build a 1-block shorter branch on g whose hash is strictly smaller than heavierTip.
		var shorterTip *externalapi.DomainHash
		for attempt := 0; attempt < 128; attempt++ {
			cand := d.addBlock(g)
			if cand.Less(heavierTip) {
				shorterTip = cand
				break
			}
		}
		if shorterTip == nil {
			continue
		}

		subDAG := append(append([]*externalapi.DomainHash(nil), heavier...), shorterTip)
		gm := d.manager()
		memo := newDAGKnightMemoForG(subDAG)

		// Partitioning must separate heavierTip and shorterTip (since their LCA is g, not in future(g)).
		futureG, err := gm.getFutureInG(nil, g, subDAG)
		if err != nil {
			t.Fatalf("seed %d: getFutureInG: %+v", seed, err)
		}
		parts := gm.partitionByLCAFuture(nil, []*externalapi.DomainHash{heavierTip, shorterTip}, futureG, memo)
		if len(parts) != 2 {
			t.Fatalf("seed %d: expected 2 partitions for conflicting tips at g, got %d", seed, len(parts))
		}

		selectedTip, ordering, err := gm.OrderDAG(nil, subDAG)
		if err != nil {
			t.Fatalf("seed %d: OrderDAG: %+v", seed, err)
		}
		if !selectedTip.Equal(heavierTip) {
			t.Fatalf("seed %d: OrderDAG selected shorter lower-hash tip %s instead of heavier tip %s",
				seed, selectedTip, heavierTip)
		}
		if len(ordering) == 0 || !ordering[len(ordering)-1].Equal(shorterTip) {
			t.Fatalf("seed %d: expected anticone tip %s after selected tip %s, got ordering %v",
				seed, shorterTip, selectedTip, ordering)
		}
		return
	}
	t.Fatal("never generated a shorter tip hashing below the heavier tip")
}

// TestPartitionByLCAFutureGroupsSharedSuffixes verifies that tips sharing a chain ancestor strictly
// after g are grouped together while tips splitting at g form separate partitions.
func TestPartitionByLCAFutureGroupsSharedSuffixes(t *testing.T) {
	d := newDKTestDAG(42)
	g := d.addBlock(d.genesis)
	shared := d.addBlock(g)
	a := d.addBlock(shared)
	b := d.addBlock(shared)
	c := d.addBlock(g)

	subDAG := []*externalapi.DomainHash{shared, a, b, c}
	gm := d.manager()
	memo := newDAGKnightMemoForG(subDAG)
	futureG, err := gm.getFutureInG(nil, g, subDAG)
	if err != nil {
		t.Fatalf("getFutureInG: %+v", err)
	}
	parts := gm.partitionByLCAFuture(nil, []*externalapi.DomainHash{a, b, c}, futureG, memo)
	if len(parts) != 2 {
		t.Fatalf("expected 2 partitions ([a, b] and [c]), got %d: %v", len(parts), parts)
	}
	sameMembers := func(got, want []*externalapi.DomainHash) bool {
		if len(got) != len(want) {
			return false
		}
		for _, w := range want {
			if !contains(got, w) {
				return false
			}
		}
		return true
	}
	ab, c1 := []*externalapi.DomainHash{a, b}, []*externalapi.DomainHash{c}
	if !(sameMembers(parts[0], ab) && sameMembers(parts[1], c1)) && !(sameMembers(parts[0], c1) && sameMembers(parts[1], ab)) {
		t.Fatalf("expected partitions {a, b} and {c} (a=%s b=%s c=%s), got %v", a, b, c, parts)
	}
}

// TestOrderDAGTruncatedTopWindowPicksLongerChain verifies that OrderDAG over a top-truncated window
// (disconnected from the common ancestor g below the window) still sees all blocks in G via
// getFutureInG and picks the longer chain over an isolated tip.
func TestOrderDAGTruncatedTopWindowPicksLongerChain(t *testing.T) {
	d := newDKTestDAG(99)
	g := d.addBlock(d.genesis)

	cur := g
	var topWindow []*externalapi.DomainHash
	for i := 0; i < 20; i++ {
		cur = d.addBlock(cur)
		if i >= 12 {
			topWindow = append(topWindow, cur)
		}
	}
	heavierTip := cur
	shorterTip := d.addBlock(g)
	topWindow = append(topWindow, shorterTip)

	gm := d.manager()
	selectedTip, _, err := gm.OrderDAG(nil, topWindow)
	if err != nil {
		t.Fatalf("OrderDAG(topWindow): %+v", err)
	}
	if !selectedTip.Equal(heavierTip) {
		t.Fatalf("OrderDAG on truncated window selected %s, expected %s", selectedTip, heavierTip)
	}
}

// TestTieBreakingUsesRealGlobalColouring verifies TieBreaking computes non-trivial colouring over
// G and deterministically picks among equal-rank competing tips without touching VirtualGenesis.
func TestTieBreakingUsesRealGlobalColouring(t *testing.T) {
	d := newDKTestDAG(7)
	g := d.addBlock(d.genesis)
	a1 := d.addBlock(g)
	a2 := d.addBlock(a1)
	b1 := d.addBlock(g)
	b2 := d.addBlock(b1)
	G := []*externalapi.DomainHash{a1, a2, b1, b2}

	gm := d.manager()
	F, err := gm.kColouringOfDAG(nil, G, 2, true, nil, newDAGKnightMemoForG(G))
	if err != nil {
		t.Fatalf("kColouringOfDAG: %+v", err)
	}
	if len(F.Blues) == 0 || len(F.Chain) == 0 {
		t.Fatalf("expected non-empty global k-colouring over G, got blues=%d chain=%d", len(F.Blues), len(F.Chain))
	}
	winner, err := gm.TieBreaking(nil, G, []*externalapi.DomainHash{a2, b2}, 2)
	if err != nil {
		t.Fatalf("TieBreaking: %+v", err)
	}
	if !winner.Equal(a2) && !winner.Equal(b2) {
		t.Fatalf("TieBreaking returned unexpected hash %s", winner)
	}
	winner2, err := gm.TieBreaking(nil, G, []*externalapi.DomainHash{b2, a2}, 2)
	if err != nil {
		t.Fatalf("TieBreaking reversed: %+v", err)
	}
	if !winner.Equal(winner2) {
		t.Fatalf("TieBreaking depends on candidate slice order: %s vs %s", winner, winner2)
	}
}

// TestLCAReadsScaleWithForkDepthNotChainLength pins the complexity fix itself: two tips forking 10
// blocks below the tip of a 50,000 block chain must be resolved by reading about 20 blocks' GHOSTDAG
// data, not 100,000.
func TestLCAReadsScaleWithForkDepthNotChainLength(t *testing.T) {
	d := newDKTestDAG(1)
	cur := d.genesis
	for i := 0; i < 50_000; i++ {
		cur = d.addBlock(cur)
	}
	a, b := cur, cur
	for i := 0; i < 10; i++ {
		a = d.addBlock(a)
		b = d.addBlock(b)
	}
	gm := d.manager()
	d.gets = 0
	lca, err := gm.latestCommonChainAncestor(nil, []*externalapi.DomainHash{a, b}, nil, newDAGKnightMemo())
	if err != nil || !lca.Equal(cur) {
		t.Fatalf("LCA = %s (%v), want %s", lca, err, cur)
	}
	if d.gets > 30 {
		t.Fatalf("LCA of a 10-deep fork read %d blocks' GHOSTDAG data", d.gets)
	}
}

func benchmarkOrderDAG(b *testing.B, tips int, legacy bool) {
	d := randomDKDAG(42, dkDAGShape{chainLen: 20_000, branches: tips, maxDepth: 200, window: 100, mergePercent: 0, nested: 0.3})
	G := d.tips()
	gm := d.manager()
	d.gets = 0
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		gm.umcVotingCache = lrucache.New[int](500, true)
		var err error
		if legacy {
			_, _, err = gm.legacyOrderDAG(nil, G)
		} else {
			_, _, err = gm.OrderDAG(nil, G)
		}
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(d.gets)/float64(b.N), "ghostdag-reads/op")
	b.ReportMetric(float64(len(G)), "tips")
}

// BenchmarkOrderDAGTips measures OrderDAG over the DAG tips, as ResolveVirtual calls it, on a
// 20,000 block chain with forks up to 200 blocks deep. The testnet chain is an order of magnitude
// longer, and the legacy cost grows linearly with it while the new cost does not.
func BenchmarkOrderDAGTips(b *testing.B) {
	for _, tips := range []int{2, 12, 50} {
		for _, legacy := range []bool{true, false} {
			name := "new"
			if legacy {
				name = "legacy"
			}
			b.Run(fmt.Sprintf("tips=%d/%s", tips, name), func(b *testing.B) { benchmarkOrderDAG(b, tips, legacy) })
		}
	}
}

// TestDAGKnightCalculateRankMatchesLegacy is the consensus-critical check left after OrderDAG's
// behavior was changed on purpose. From block version 6 dynamicKForBlock colors every block with
// K = CalculateRank(parents, parents), so a change in CalculateRank changes blue scores and blue work
// in headers and splits the network. The legacy oracle computes its anticones with its own
// AnticoneFromBlocks call (legacyGetAnticone), so it cannot follow a change to getAnticone.
//
// Parent sets where one parent is an ancestor of another are included on purpose: they are valid
// before ParentsIncestVersion (10), and they are where an anticone restricted to G gives a different
// rank than AnticoneFromBlocks. Restricting the rank path's anticone changed the rank of about one
// such set in 170.
func TestDAGKnightCalculateRankMatchesLegacy(t *testing.T) {
	for seed := int64(1); seed <= 300; seed++ {
		rng := rand.New(rand.NewSource(seed * 104729))
		d := randomDKDAG(seed, dkDAGShape{
			chainLen:     2 + rng.Intn(12),
			branches:     1 + rng.Intn(4),
			maxDepth:     1 + rng.Intn(3),
			window:       1 + rng.Intn(4),
			mergePercent: rng.Intn(60),
			nested:       rng.Float64(),
		})
		n := 3 + rng.Intn(min(8, len(d.blocks)-2))
		G := append([]*externalapi.DomainHash(nil), d.blocks[len(d.blocks)-n:]...)
		newGM, oldGM := d.manager(), d.manager()
		for i := 0; i < 3; i++ {
			P := randomSubset(rng, G, 1+rng.Intn(3))
			newRank, newErr := newGM.CalculateRank(nil, P, G)
			oldRank, oldErr := oldGM.legacyCalculateRank(nil, P, G)
			if !errorsMatch(newErr, oldErr) || newRank != oldRank {
				t.Fatalf("seed %d: CalculateRank = %d (%v), legacy %d (%v)", seed, newRank, newErr, oldRank, oldErr)
			}
		}
	}

	for seed := int64(1); seed <= 400; seed++ {
		rng := rand.New(rand.NewSource(seed * 7919))
		d := randomDKDAG(seed, dkDAGShape{
			chainLen:     5 + rng.Intn(120),
			branches:     1 + rng.Intn(20),
			maxDepth:     1 + rng.Intn(20),
			window:       1 + rng.Intn(30),
			mergePercent: 20 + rng.Intn(60),
			nested:       rng.Float64(),
		})
		newGM, oldGM := d.manager(), d.manager()
		for _, block := range d.blocks {
			parents := d.parents[*block]
			if len(parents) < 2 || len(parents) > 10 {
				continue
			}
			newRank, newErr := newGM.CalculateRank(nil, parents, parents)
			oldRank, oldErr := oldGM.legacyCalculateRank(nil, parents, parents)
			if !errorsMatch(newErr, oldErr) || newRank != oldRank {
				t.Fatalf("seed %d block %s (%d parents): dynamic K = %d (%v), legacy %d (%v)", seed, block,
					len(parents), newRank, newErr, oldRank, oldErr)
			}
		}
	}

	// Random sets of recent blocks as (parents, parents), most of them with a block and one of its ancestors.
	for seed := int64(1); seed <= 1500; seed++ {
		rng := rand.New(rand.NewSource(seed * 31337))
		d := randomDKDAG(seed, dkDAGShape{
			chainLen:     3 + rng.Intn(14),
			branches:     1 + rng.Intn(5),
			maxDepth:     1 + rng.Intn(4),
			window:       1 + rng.Intn(5),
			mergePercent: rng.Intn(60),
			nested:       rng.Float64(),
		})
		newGM, oldGM := d.manager(), d.manager()
		recent := d.blocks[max(0, len(d.blocks)-10):]
		for i := 0; i < 6; i++ {
			n := 2 + rng.Intn(min(5, len(recent)-1))
			parents := make([]*externalapi.DomainHash, 0, n)
			for _, j := range rng.Perm(len(recent))[:n] {
				parents = append(parents, recent[j])
			}
			newRank, newErr := newGM.CalculateRank(nil, parents, parents)
			oldRank, oldErr := oldGM.legacyCalculateRank(nil, parents, parents)
			if !errorsMatch(newErr, oldErr) || newRank != oldRank {
				t.Fatalf("seed %d set %d %v: dynamic K = %d (%v), legacy %d (%v)", seed, i, parents, newRank, newErr,
					oldRank, oldErr)
			}
		}
	}
}
