package reachabilitymanager

import (
	"math/rand"
	"sort"
	"strings"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model"
	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/pkg/errors"
)

// findNextAncestorBySortedSearch is how FindNextAncestor found the child before: a binary search
// over a sorted copy of the children.
func findNextAncestorBySortedSearch(t *testing.T, rt *reachabilityManager, stagingArea *model.StagingArea,
	descendant, ancestor *externalapi.DomainHash,
) (*externalapi.DomainHash, bool) {
	children, err := rt.children(stagingArea, ancestor)
	if err != nil {
		t.Fatalf("children: %s", err)
	}
	sorted := append([]*externalapi.DomainHash{}, children...)
	sort.Slice(sorted, func(i, j int) bool {
		iInterval, _ := rt.interval(stagingArea, sorted[i])
		jInterval, _ := rt.interval(stagingArea, sorted[j])
		return iInterval.Start < jInterval.Start
	})
	index, found, err := rt.findAncestorIndexOfNode(stagingArea, sorted, descendant)
	if err != nil || !found {
		return nil, false
	}
	return sorted[index], true
}

// TestFindNextAncestorAnswersAsTheSortedSearchDid pins that FindNextAncestor gives the child the
// binary search over sorted children gave, for children stored in any order, for descendants inside a
// child's interval, in a gap between children and below all of them.
func TestFindNextAncestorAnswersAsTheSortedSearchDid(t *testing.T) {
	dataStore := newReachabilityDataStoreMock()
	manager := New(nil, nil, dataStore).(*reachabilityManager)
	helper := newTestHelper(manager, t, dataStore)
	stagingArea := model.NewStagingArea()

	const childCount = 64
	ancestor := helper.newNodeWithInterval(stagingArea, newReachabilityInterval(1, 100*childCount+100))

	// Children [100i+50, 100i+99], so that 100i+1..100i+49 is a gap, stored in shuffled order.
	children := make([]*externalapi.DomainHash, childCount)
	for i := range children {
		start := uint64(100*i + 50)
		children[i] = helper.newNodeWithInterval(stagingArea, newReachabilityInterval(start, start+49))
	}
	random := rand.New(rand.NewSource(1))
	for _, i := range random.Perm(childCount) {
		if err := manager.stageAddChild(stagingArea, ancestor, children[i]); err != nil {
			t.Fatalf("stageAddChild: %s", err)
		}
	}

	for i, child := range children {
		got, err := manager.FindNextAncestor(stagingArea, child, ancestor)
		if err != nil || !got.Equal(child) {
			t.Fatalf("child %d as descendant: got %v, %v, want the child itself", i, got, err)
		}
	}

	for end := uint64(1); end <= 100*childCount+100; end += 7 {
		descendant := helper.newNodeWithInterval(stagingArea, newReachabilityInterval(end, end))
		want, found := findNextAncestorBySortedSearch(t, manager, stagingArea, descendant, ancestor)
		got, err := manager.FindNextAncestor(stagingArea, descendant, ancestor)
		if !found {
			if err == nil {
				t.Fatalf("descendant [%d, %d]: got %s, want an error as before", end, end, got)
			}
			continue
		}
		if err != nil || !got.Equal(want) {
			t.Fatalf("descendant [%d, %d]: got %v, %v, want %s as before", end, end, got, err, want)
		}
	}
}

// failingReadDataStore fails to read a block that has no reachability data, as a store does.
type failingReadDataStore struct {
	*reachabilityDataStoreMock
}

func (r failingReadDataStore) ReachabilityData(_ model.DBReader, _ *model.StagingArea, blockHash *externalapi.DomainHash,
) (model.ReachabilityData, error) {
	data, ok := r.reachabilityDataStaging[*blockHash]
	if !ok {
		return nil, errors.Errorf("no reachability data for %s", blockHash)
	}
	return data, nil
}

// TestFindNextAncestorReturnsAFailedIntervalRead pins that a child whose interval cannot be read is an
// error, not a child that is skipped, wherever it is stored: the sorted search skipped it in front of
// the child it found and returned that child, and turned it into "not an ancestor" behind it.
func TestFindNextAncestorReturnsAFailedIntervalRead(t *testing.T) {
	for _, unreadableFirst := range []bool{true, false} {
		dataStore := newReachabilityDataStoreMock()
		manager := New(nil, nil, failingReadDataStore{dataStore}).(*reachabilityManager)
		helper := newTestHelper(manager, t, dataStore)
		stagingArea := model.NewStagingArea()

		ancestor := helper.newNodeWithInterval(stagingArea, newReachabilityInterval(1, 1000))
		child := helper.newNodeWithInterval(stagingArea, newReachabilityInterval(1, 500))
		unreadable := helper.generateHash()
		children := []*externalapi.DomainHash{child, unreadable}
		if unreadableFirst {
			children = []*externalapi.DomainHash{unreadable, child}
		}
		for _, c := range children {
			if err := manager.stageAddChild(stagingArea, ancestor, c); err != nil {
				t.Fatalf("stageAddChild: %s", err)
			}
		}

		got, err := manager.FindNextAncestor(stagingArea, child, ancestor)
		if err == nil || !strings.Contains(err.Error(), "no reachability data for "+unreadable.String()) {
			t.Fatalf("unreadable child first %t: got %v, %v, want the read error of %s", unreadableFirst, got, err, unreadable)
		}
	}
}
