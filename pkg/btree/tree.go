package btree

import (
	"bytes"
	"errors"
	"fmt"
	"sort"

	"github.com/retgere5/emberdb/pkg/pager"
)

// PageStore is where the tree keeps its pages. The tree never touches page 0
// and treats page id 0 as "no page" in its leaf links.
type PageStore interface {
	PageSize() int
	ReadPage(id pager.PageID) (pager.Page, error)
	WritePage(id pager.PageID, data pager.Page) error
	AllocatePage() (pager.PageID, error)
	FreePage(id pager.PageID) error
}

// ErrEntryTooLarge is returned by Insert for a key and value that do not fit
// the page size. Nothing has been changed when it is returned.
var ErrEntryTooLarge = errors.New("entry too large")

// Tree is a B+tree stored in the pages of a PageStore. The caller keeps track
// of the root page id; it changes when the tree grows or shrinks.
type Tree struct {
	store  PageStore
	rootID pager.PageID
}

// Create allocates an empty leaf as the root of a new tree.
func Create(store PageStore) (*Tree, error) {
	id, err := store.AllocatePage()
	if err != nil {
		return nil, err
	}
	t := &Tree{store: store, rootID: id}
	if err := t.storeNode(id, &node{isLeaf: true}); err != nil {
		return nil, err
	}
	return t, nil
}

// New returns the existing tree whose root is the given page.
func New(store PageStore, root pager.PageID) *Tree {
	return &Tree{store: store, rootID: root}
}

// Root returns the page id of the root.
func (t *Tree) Root() pager.PageID { return t.rootID }

func (t *Tree) loadNode(id pager.PageID) (*node, error) {
	buf, err := t.store.ReadPage(id)
	if err != nil {
		return nil, err
	}
	return deserialize(buf)
}

func (t *Tree) storeNode(id pager.PageID, n *node) error {
	buf, err := n.serialize(t.store.PageSize())
	if err != nil {
		return err
	}
	return t.store.WritePage(id, buf)
}

// leafSearch returns the index where key is or should be inserted.
func leafSearch(n *node, key []byte) int {
	return sort.Search(len(n.keys), func(i int) bool {
		return bytes.Compare(n.keys[i], key) >= 0
	})
}

// childIndex returns which child of an internal node to descend into for key.
func childIndex(n *node, key []byte) int {
	// first separator strictly greater than key -> its left child
	i := sort.Search(len(n.keys), func(i int) bool {
		return bytes.Compare(n.keys[i], key) > 0
	})
	return i
}

// Search returns the value for key if present.
func (t *Tree) Search(key []byte) ([]byte, bool, error) {
	id := t.rootID
	for {
		n, err := t.loadNode(id)
		if err != nil {
			return nil, false, err
		}
		if n.isLeaf {
			i := leafSearch(n, key)
			if i < len(n.keys) && bytes.Equal(n.keys[i], key) {
				return n.values[i], true, nil
			}
			return nil, false, nil
		}
		id = n.children[childIndex(n, key)]
	}
}

// maxEntryBytes is the largest a single entry may be, so at least 3 fit per page.
func (t *Tree) maxEntryBytes() int {
	return (t.store.PageSize() - headerSize) / 3
}

// MaxEntrySize returns how many bytes a key and its value may take together
// in a tree with pages of the given size. Insert rejects anything larger.
func MaxEntrySize(pageSize int) int {
	return (pageSize-headerSize)/3 - 4 // each entry also stores two 2-byte lengths
}

// Insert adds or updates key->value, splitting nodes as needed.
func (t *Tree) Insert(key, value []byte) error {
	if n := 2 + len(key) + 2 + len(value); n > t.maxEntryBytes() {
		return fmt.Errorf("%w: %d bytes (max %d)", ErrEntryTooLarge, n, t.maxEntryBytes())
	}
	split, sepKey, rightID, err := t.insert(t.rootID, key, value)
	if err != nil {
		return err
	}
	if split {
		newRoot := &node{
			isLeaf:   false,
			keys:     [][]byte{sepKey},
			children: []pager.PageID{t.rootID, rightID},
		}
		newRootID, err := t.store.AllocatePage()
		if err != nil {
			return err
		}
		if err := t.storeNode(newRootID, newRoot); err != nil {
			return err
		}
		t.rootID = newRootID
	}
	return nil
}

// insert descends to the correct leaf, inserts, and splits on the way back up.
// When a node splits it returns the separator key and the new right page id.
func (t *Tree) insert(id pager.PageID, key, value []byte) (bool, []byte, pager.PageID, error) {
	n, err := t.loadNode(id)
	if err != nil {
		return false, nil, 0, err
	}

	if n.isLeaf {
		i := leafSearch(n, key)
		if i < len(n.keys) && bytes.Equal(n.keys[i], key) {
			n.values[i] = append([]byte(nil), value...)
		} else {
			n.keys = insertBytesAt(n.keys, i, key)
			n.values = insertBytesAt(n.values, i, value)
		}
		if n.sizeBytes() <= t.store.PageSize() {
			return false, nil, 0, t.storeNode(id, n)
		}
		return t.splitLeaf(id, n)
	}

	ci := childIndex(n, key)
	split, sepKey, rightID, err := t.insert(n.children[ci], key, value)
	if err != nil {
		return false, nil, 0, err
	}
	if !split {
		return false, nil, 0, nil
	}
	// Place the separator and the new right child into this internal node.
	n.keys = insertBytesAt(n.keys, ci, sepKey)
	n.children = insertChildAt(n.children, ci+1, rightID)
	if n.sizeBytes() <= t.store.PageSize() {
		return false, nil, 0, t.storeNode(id, n)
	}
	return t.splitInternal(id, n)
}

// splitLeaf splits an overfull leaf into [id | newRight] and returns the
// separator (first key of the right leaf).
func (t *Tree) splitLeaf(id pager.PageID, n *node) (bool, []byte, pager.PageID, error) {
	mid := leafSplitPoint(n)
	right := &node{
		isLeaf:   true,
		keys:     append([][]byte(nil), n.keys[mid:]...),
		values:   append([][]byte(nil), n.values[mid:]...),
		nextLeaf: n.nextLeaf,
	}
	rightID, err := t.store.AllocatePage()
	if err != nil {
		return false, nil, 0, err
	}
	n.keys = n.keys[:mid]
	n.values = n.values[:mid]
	n.nextLeaf = rightID
	if err := t.storeNode(id, n); err != nil {
		return false, nil, 0, err
	}
	if err := t.storeNode(rightID, right); err != nil {
		return false, nil, 0, err
	}
	sep := append([]byte(nil), right.keys[0]...)
	return true, sep, rightID, nil
}

// splitInternal splits an overfull internal node, promoting the middle key.
func (t *Tree) splitInternal(id pager.PageID, n *node) (bool, []byte, pager.PageID, error) {
	mid := internalSplitPoint(n)
	sep := append([]byte(nil), n.keys[mid]...)
	right := &node{
		isLeaf:   false,
		keys:     append([][]byte(nil), n.keys[mid+1:]...),
		children: append([]pager.PageID(nil), n.children[mid+1:]...),
	}
	rightID, err := t.store.AllocatePage()
	if err != nil {
		return false, nil, 0, err
	}
	n.keys = n.keys[:mid]
	n.children = n.children[:mid+1]
	if err := t.storeNode(id, n); err != nil {
		return false, nil, 0, err
	}
	if err := t.storeNode(rightID, right); err != nil {
		return false, nil, 0, err
	}
	return true, sep, rightID, nil
}

// Splits divide a node by bytes, not by entry count. Entries can differ a lot
// in size, and a node cut in the middle by count can leave the large entries
// together in a half that does not fit a page. An entry takes at most a third
// of a page, so dividing the bytes of an overfull node evenly always gives two
// halves that fit.

// entrySize returns the serialized size of entry i of n.
func entrySize(n *node, i int) int {
	if n.isLeaf {
		return 2 + len(n.keys[i]) + 2 + len(n.values[i])
	}
	return 2 + len(n.keys[i]) + 4
}

// leafSplitPoint returns how many entries of an overfull leaf go to the left
// half: the boundary between entries that comes closest to half the bytes.
func leafSplitPoint(n *node) int {
	total := n.sizeBytes() - headerSize
	best, bestDiff, left := 1, -1, 0
	for i := 1; i < len(n.keys); i++ {
		left += entrySize(n, i-1)
		diff := 2*left - total
		if diff < 0 {
			diff = -diff
		}
		if bestDiff < 0 || diff < bestDiff {
			best, bestDiff = i, diff
		}
	}
	return best
}

// internalSplitPoint returns the index of the key an overfull internal node
// promotes: the key whose entry holds the middle byte of the node, so the keys
// on either side of it take at most half the node each.
func internalSplitPoint(n *node) int {
	half := (n.sizeBytes() - headerSize) / 2
	sum := 0
	for i := range n.keys {
		sum += entrySize(n, i)
		if sum > half {
			return i
		}
	}
	return len(n.keys) - 1
}

func insertBytesAt(s [][]byte, i int, v []byte) [][]byte {
	s = append(s, nil)
	copy(s[i+1:], s[i:])
	s[i] = append([]byte(nil), v...)
	return s
}

func insertChildAt(s []pager.PageID, i int, v pager.PageID) []pager.PageID {
	s = append(s, 0)
	copy(s[i+1:], s[i:])
	s[i] = v
	return s
}

// Scan visits every key in ascending order until fn returns false.
func (t *Tree) Scan(fn func(key, value []byte) bool) error {
	return t.ScanFrom(nil, fn)
}

// ScanFrom visits every key that is at least start, in ascending order,
// until fn returns false. It goes down to the leaf where start belongs and
// then follows the leaf chain.
func (t *Tree) ScanFrom(start []byte, fn func(key, value []byte) bool) error {
	n, err := t.loadNode(t.rootID)
	if err != nil {
		return err
	}
	for !n.isLeaf {
		if n, err = t.loadNode(n.children[childIndex(n, start)]); err != nil {
			return err
		}
	}
	for i := leafSearch(n, start); ; i = 0 {
		for ; i < len(n.keys); i++ {
			if !fn(n.keys[i], n.values[i]) {
				return nil
			}
		}
		if n.nextLeaf == 0 {
			return nil
		}
		if n, err = t.loadNode(n.nextLeaf); err != nil {
			return err
		}
	}
}

// Delete removes key if present, rebalancing as needed.
func (t *Tree) Delete(key []byte) (bool, error) {
	existed, err := t.del(t.rootID, key)
	if err != nil || !existed {
		return existed, err
	}
	// If the root is now an internal node with a single child, shrink the tree.
	root, err := t.loadNode(t.rootID)
	if err != nil {
		return true, err
	}
	if !root.isLeaf && len(root.keys) == 0 {
		old := t.rootID
		t.rootID = root.children[0]
		if err := t.store.FreePage(old); err != nil {
			return true, err
		}
	}
	return true, nil
}

// del removes key from the subtree at id; the parent repairs child underflow.
func (t *Tree) del(id pager.PageID, key []byte) (bool, error) {
	n, err := t.loadNode(id)
	if err != nil {
		return false, err
	}
	if n.isLeaf {
		i := leafSearch(n, key)
		if i >= len(n.keys) || !bytes.Equal(n.keys[i], key) {
			return false, nil
		}
		n.keys = append(n.keys[:i], n.keys[i+1:]...)
		n.values = append(n.values[:i], n.values[i+1:]...)
		return true, t.storeNode(id, n)
	}
	ci := childIndex(n, key)
	existed, err := t.del(n.children[ci], key)
	if err != nil || !existed {
		return existed, err
	}
	child, err := t.loadNode(n.children[ci])
	if err != nil {
		return true, err
	}
	if child.sizeBytes() >= t.store.PageSize()/2 {
		return true, nil // no underflow
	}
	if err := t.rebalance(n, ci); err != nil {
		return true, err
	}
	return true, t.storeNode(id, n)
}

// rebalance repairs an underfull child at parent.children[ci]. It merges the
// child with a sibling when the merged node fits in a page; otherwise it
// borrows a single entry from a sibling that can spare one. Merging never
// produces a node larger than a page, so a delete can't overflow serialize.
func (t *Tree) rebalance(parent *node, ci int) error {
	childID := parent.children[ci]
	child, err := t.loadNode(childID)
	if err != nil {
		return err
	}
	pageSize := t.store.PageSize()

	// Prefer a merge that fits within a page.
	if ci > 0 {
		leftID := parent.children[ci-1]
		left, err := t.loadNode(leftID)
		if err != nil {
			return err
		}
		if mergedSizeBytes(left, child, parent.keys[ci-1]) <= pageSize {
			t.mergeInto(parent, ci-1, left, child)
			if err := t.storeNode(leftID, left); err != nil {
				return err
			}
			return t.store.FreePage(childID)
		}
	}
	if ci < len(parent.children)-1 {
		rightID := parent.children[ci+1]
		right, err := t.loadNode(rightID)
		if err != nil {
			return err
		}
		if mergedSizeBytes(child, right, parent.keys[ci]) <= pageSize {
			t.mergeInto(parent, ci, child, right)
			if err := t.storeNode(childID, child); err != nil {
				return err
			}
			return t.store.FreePage(rightID)
		}
	}

	// No merge fits: borrow one entry from a sibling that can spare it, but only
	// when the separator moved up into the parent keeps the parent within a
	// page. With variable-length keys the new separator can be longer than the
	// old one, which would otherwise overflow the parent on the next store.
	if ci > 0 {
		leftID := parent.children[ci-1]
		left, err := t.loadNode(leftID)
		if err != nil {
			return err
		}
		if spareAfterGive(left) && parentSizeAfterBorrowLeft(parent, left, ci) <= pageSize {
			t.borrowFromLeft(parent, ci, left, child)
			return t.storeMany(map[pager.PageID]*node{leftID: left, childID: child})
		}
	}
	if ci < len(parent.children)-1 {
		rightID := parent.children[ci+1]
		right, err := t.loadNode(rightID)
		if err != nil {
			return err
		}
		if spareAfterGive(right) && parentSizeAfterBorrowRight(parent, right, ci) <= pageSize {
			t.borrowFromRight(parent, ci, child, right)
			return t.storeMany(map[pager.PageID]*node{childID: child, rightID: right})
		}
	}

	// No merge fits and no borrow can move a separator up without overflowing
	// the parent (or every sibling holds a single oversized entry); leave the
	// child underfull but valid rather than corrupt a page.
	return nil
}

// mergedSizeBytes returns the serialized size the merged node would have if
// left and right were combined. For internal nodes the parent separator sep is
// pulled down as an extra key, so it is counted; for leaves sep is ignored.
func mergedSizeBytes(left, right *node, sep []byte) int {
	if left.isLeaf {
		return left.sizeBytes() + right.sizeBytes() - headerSize
	}
	return left.sizeBytes() + right.sizeBytes() - headerSize + 2 + len(sep) + 4
}

// parentSizeAfterBorrowLeft returns the parent's serialized size after the child
// borrows one entry from its left sibling at ci-1. The borrow replaces the
// separator parent.keys[ci-1] with left's last key, so only that key's length
// changes; every parent key is stored as len(2)+key+child(4).
func parentSizeAfterBorrowLeft(parent, left *node, ci int) int {
	oldSep := parent.keys[ci-1]
	newSep := left.keys[len(left.keys)-1]
	return parent.sizeBytes() - len(oldSep) + len(newSep)
}

// parentSizeAfterBorrowRight returns the parent's serialized size after the
// child borrows one entry from its right sibling at ci+1. The borrow replaces
// the separator parent.keys[ci] with right's new first key: for an internal
// sibling its current first key moves up; for a leaf sibling its first key moves
// into the child and the following key becomes the separator.
func parentSizeAfterBorrowRight(parent, right *node, ci int) int {
	oldSep := parent.keys[ci]
	var newSep []byte
	if right.isLeaf {
		newSep = right.keys[1]
	} else {
		newSep = right.keys[0]
	}
	return parent.sizeBytes() - len(oldSep) + len(newSep)
}

// spareAfterGive reports whether a node can lose one entry and stay non-empty.
func spareAfterGive(n *node) bool { return len(n.keys) > 1 }

// borrowFromLeft moves left's last entry into child's front and updates the
// separator in the parent.
func (t *Tree) borrowFromLeft(parent *node, ci int, left, child *node) {
	last := len(left.keys) - 1
	if child.isLeaf {
		child.keys = insertBytesAt(child.keys, 0, left.keys[last])
		child.values = insertBytesAt(child.values, 0, left.values[last])
		left.keys = left.keys[:last]
		left.values = left.values[:last]
		parent.keys[ci-1] = append([]byte(nil), child.keys[0]...)
	} else {
		sep := parent.keys[ci-1]
		child.keys = insertBytesAt(child.keys, 0, sep)
		child.children = insertChildAt(child.children, 0, left.children[len(left.children)-1])
		parent.keys[ci-1] = append([]byte(nil), left.keys[last]...)
		left.keys = left.keys[:last]
		left.children = left.children[:len(left.children)-1]
	}
}

// borrowFromRight moves right's first entry into child's end and updates the
// separator in the parent.
func (t *Tree) borrowFromRight(parent *node, ci int, child, right *node) {
	if child.isLeaf {
		child.keys = append(child.keys, append([]byte(nil), right.keys[0]...))
		child.values = append(child.values, append([]byte(nil), right.values[0]...))
		right.keys = right.keys[1:]
		right.values = right.values[1:]
		parent.keys[ci] = append([]byte(nil), right.keys[0]...)
	} else {
		sep := parent.keys[ci]
		child.keys = append(child.keys, append([]byte(nil), sep...))
		child.children = append(child.children, right.children[0])
		parent.keys[ci] = append([]byte(nil), right.keys[0]...)
		right.keys = right.keys[1:]
		right.children = right.children[1:]
	}
}

// mergeInto folds the right node into the left node. sepIndex is the index of
// the separator in the parent between them; it is removed.
func (t *Tree) mergeInto(parent *node, sepIndex int, left, right *node) {
	if left.isLeaf {
		left.keys = append(left.keys, right.keys...)
		left.values = append(left.values, right.values...)
		left.nextLeaf = right.nextLeaf
	} else {
		left.keys = append(left.keys, append([]byte(nil), parent.keys[sepIndex]...))
		left.keys = append(left.keys, right.keys...)
		left.children = append(left.children, right.children...)
	}
	parent.keys = append(parent.keys[:sepIndex], parent.keys[sepIndex+1:]...)
	parent.children = append(parent.children[:sepIndex+1], parent.children[sepIndex+2:]...)
}

// storeMany writes several nodes; used when a rebalance touches two pages.
func (t *Tree) storeMany(m map[pager.PageID]*node) error {
	for id, n := range m {
		if err := t.storeNode(id, n); err != nil {
			return err
		}
	}
	return nil
}

// errRevisited is the error for a page that is reachable by two paths from the
// root: a cycle or a shared page, neither of which a valid tree has.
func errRevisited(id pager.PageID) error {
	return fmt.Errorf("page %d is reachable more than once from the root", id)
}

// Pages calls fn once for every page reachable from the root, root first. In
// a valid tree no page is reachable twice, so it returns an error when it
// meets a page again, which a damaged file can cause with a cycle.
func (t *Tree) Pages(fn func(id pager.PageID) error) error {
	return t.pages(t.rootID, map[pager.PageID]bool{}, fn)
}

func (t *Tree) pages(id pager.PageID, seen map[pager.PageID]bool, fn func(id pager.PageID) error) error {
	if seen[id] {
		return errRevisited(id)
	}
	seen[id] = true
	if err := fn(id); err != nil {
		return err
	}
	n, err := t.loadNode(id)
	if err != nil {
		return err
	}
	if n.isLeaf {
		return nil
	}
	for _, c := range n.children {
		if err := t.pages(c, seen, fn); err != nil {
			return err
		}
	}
	return nil
}

// Check verifies the tree's structure: key order and bounds in every node,
// child counts, equal leaf depth, and a globally ordered leaf chain. A page
// that can be reached twice from the root is an error.
func (t *Tree) Check() error {
	if _, err := t.checkNode(t.rootID, nil, nil, true, map[pager.PageID]bool{}); err != nil {
		return err
	}
	// Is the leaf chain globally ordered? checkNode has shown that the pointers
	// to children lead to no cycle, so the leftmost leaf is safe to find. The
	// chain has its own pointers, which can form a cycle of leaves.
	id := t.rootID
	n, err := t.loadNode(id)
	if err != nil {
		return err
	}
	for !n.isLeaf {
		id = n.children[0]
		if n, err = t.loadNode(id); err != nil {
			return err
		}
	}
	var prev []byte
	first := true
	leaves := map[pager.PageID]bool{}
	for {
		if leaves[id] {
			return errRevisited(id)
		}
		leaves[id] = true
		for _, k := range n.keys {
			if !first && bytes.Compare(prev, k) >= 0 {
				return fmt.Errorf("leaf chain not ordered: %q >= %q", prev, k)
			}
			prev = k
			first = false
		}
		if n.nextLeaf == 0 {
			return nil
		}
		id = n.nextLeaf
		if n, err = t.loadNode(id); err != nil {
			return err
		}
	}
}

// checkNode returns the depth of the subtree and validates ordering/bounds.
// lo/hi are inherited bounds from ancestors (nil = unbounded). seen holds the
// pages visited so far.
func (t *Tree) checkNode(id pager.PageID, lo, hi []byte, isRoot bool, seen map[pager.PageID]bool) (int, error) {
	if seen[id] {
		return 0, errRevisited(id)
	}
	seen[id] = true
	n, err := t.loadNode(id)
	if err != nil {
		return 0, err
	}
	for i := range n.keys {
		if i > 0 && bytes.Compare(n.keys[i-1], n.keys[i]) >= 0 {
			return 0, fmt.Errorf("keys not increasing in page %d", id)
		}
		if lo != nil && bytes.Compare(n.keys[i], lo) < 0 {
			return 0, fmt.Errorf("key %q below lower bound %q in page %d", n.keys[i], lo, id)
		}
		if hi != nil && bytes.Compare(n.keys[i], hi) >= 0 {
			// upper bound is EXCLUSIVE: a left child's keys must be strictly below the separator (hi);
			// a key equal to hi belongs to the right sibling (B+tree: sep = right leaf's first key).
			return 0, fmt.Errorf("key %q at or above upper bound %q in page %d", n.keys[i], hi, id)
		}
	}
	if n.isLeaf {
		return 1, nil
	}
	if len(n.children) != len(n.keys)+1 {
		return 0, fmt.Errorf("internal page %d: %d children, %d keys", id, len(n.children), len(n.keys))
	}
	depth := -1
	for i, childID := range n.children {
		clo, chi := lo, hi
		if i > 0 {
			clo = n.keys[i-1]
		}
		if i < len(n.keys) {
			chi = n.keys[i]
		}
		d, err := t.checkNode(childID, clo, chi, false, seen)
		if err != nil {
			return 0, err
		}
		if depth == -1 {
			depth = d
		} else if d != depth {
			return 0, fmt.Errorf("uneven leaf depth under page %d", id)
		}
	}
	return depth + 1, nil
}
