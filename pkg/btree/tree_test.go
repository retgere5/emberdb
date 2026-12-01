package btree

import (
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/retgere5/emberdb/pkg/pager"
)

// memStore is an in-memory PageStore for tests. Ids start at 1 because page 0
// belongs to the database layer and 0 means "no page" in leaf links. Reading or
// writing a freed page is an error, so use-after-free shows up in tests.
type memStore struct {
	pageSize int
	pages    map[pager.PageID]pager.Page
	next     pager.PageID
	free     map[pager.PageID]bool
}

func newMemStore(pageSize int) *memStore {
	return &memStore{
		pageSize: pageSize,
		pages:    map[pager.PageID]pager.Page{},
		next:     1,
		free:     map[pager.PageID]bool{},
	}
}

func (s *memStore) PageSize() int { return s.pageSize }

func (s *memStore) ReadPage(id pager.PageID) (pager.Page, error) {
	p, ok := s.pages[id]
	if !ok || s.free[id] {
		return nil, fmt.Errorf("read of unallocated page %d", id)
	}
	return append(pager.Page(nil), p...), nil
}

func (s *memStore) WritePage(id pager.PageID, data pager.Page) error {
	if _, ok := s.pages[id]; !ok || s.free[id] {
		return fmt.Errorf("write to unallocated page %d", id)
	}
	if len(data) != s.pageSize {
		return fmt.Errorf("page data length %d != page size %d", len(data), s.pageSize)
	}
	s.pages[id] = append(pager.Page(nil), data...)
	return nil
}

// AllocatePage reuses the lowest free id, so tests stay deterministic.
func (s *memStore) AllocatePage() (pager.PageID, error) {
	var id pager.PageID
	for f := range s.free {
		if id == 0 || f < id {
			id = f
		}
	}
	if id != 0 {
		delete(s.free, id)
	} else {
		id = s.next
		s.next++
	}
	s.pages[id] = make(pager.Page, s.pageSize)
	return id, nil
}

func (s *memStore) FreePage(id pager.PageID) error {
	if id == 0 {
		return errors.New("free of page 0")
	}
	if _, ok := s.pages[id]; !ok {
		return fmt.Errorf("free of unknown page %d", id)
	}
	if s.free[id] {
		return fmt.Errorf("double free of page %d", id)
	}
	s.free[id] = true
	return nil
}

func newTree(t *testing.T, pageSize int) (*Tree, *memStore) {
	t.Helper()
	s := newMemStore(pageSize)
	tr, err := Create(s)
	if err != nil {
		t.Fatal(err)
	}
	return tr, s
}

// assertNoLeaks checks that every allocated page is either reachable from the
// root or on the free list, and never both.
func assertNoLeaks(t *testing.T, tr *Tree, s *memStore) {
	t.Helper()
	reachable := map[pager.PageID]bool{}
	if err := tr.Pages(func(id pager.PageID) error {
		if reachable[id] {
			return fmt.Errorf("page %d visited twice", id)
		}
		reachable[id] = true
		return nil
	}); err != nil {
		t.Fatalf("Pages: %v", err)
	}
	for id := range reachable {
		if s.free[id] {
			t.Fatalf("page %d is both reachable and free", id)
		}
	}
	for id := range s.pages {
		if !reachable[id] && !s.free[id] {
			t.Fatalf("page %d leaked: neither reachable nor free", id)
		}
	}
}

func TestInsertSearchSmall(t *testing.T) {
	tr, _ := newTree(t, 4096)
	pairs := map[string]string{"a": "1", "b": "2", "c": "3"}
	for k, v := range pairs {
		if err := tr.Insert([]byte(k), []byte(v)); err != nil {
			t.Fatalf("Insert %s: %v", k, err)
		}
	}
	for k, want := range pairs {
		got, found, err := tr.Search([]byte(k))
		if err != nil || !found || string(got) != want {
			t.Fatalf("Search %s = (%q,%v,%v), want %s", k, got, found, err, want)
		}
	}
	if _, found, _ := tr.Search([]byte("zzz")); found {
		t.Fatal("found nonexistent key")
	}
}

func TestInsertUpdatesValue(t *testing.T) {
	tr, _ := newTree(t, 4096)
	tr.Insert([]byte("k"), []byte("v1"))
	tr.Insert([]byte("k"), []byte("v2"))
	got, _, _ := tr.Search([]byte("k"))
	if string(got) != "v2" {
		t.Fatalf("got %q, want v2", got)
	}
}

func TestLeafSplitAndSearch(t *testing.T) {
	tr, _ := newTree(t, 128) // small page makes a split easy to trigger
	keys := []string{"01", "02", "03", "04", "05", "06", "07", "08", "09", "10",
		"11", "12", "13", "14", "15", "16", "17", "18", "19", "20"}
	for _, k := range keys {
		if err := tr.Insert([]byte(k), []byte("v"+k)); err != nil {
			t.Fatalf("Insert %s: %v", k, err)
		}
	}
	for _, k := range keys {
		got, found, err := tr.Search([]byte(k))
		if err != nil || !found || string(got) != "v"+k {
			t.Fatalf("Search %s = (%q,%v,%v)", k, got, found, err)
		}
	}
	// The root should no longer be a leaf (the tree has grown).
	root, _ := tr.loadNode(tr.rootID)
	if root.isLeaf {
		t.Fatal("root should have grown into an internal node")
	}
}

func TestMultiLevelSplitAndLeafChain(t *testing.T) {
	tr, _ := newTree(t, 64) // tiny page -> 3-level tree, exercises splitInternal
	const n = 100
	key := func(i int) []byte {
		return []byte{'0' + byte(i/100), '0' + byte((i/10)%10), '0' + byte(i%10)}
	}
	for i := 0; i < n; i++ {
		if err := tr.Insert(key(i), []byte("v")); err != nil {
			t.Fatalf("Insert %d: %v", i, err)
		}
	}
	// Did splitInternal actually run: root internal AND root's first child also internal (>=3 levels).
	root, err := tr.loadNode(tr.rootID)
	if err != nil {
		t.Fatal(err)
	}
	if root.isLeaf {
		t.Fatal("root should be internal after 100 inserts on a 64B page")
	}
	firstChild, err := tr.loadNode(root.children[0])
	if err != nil {
		t.Fatal(err)
	}
	if firstChild.isLeaf {
		t.Fatal("tree should be >= 3 levels (root child also internal): splitInternal not exercised")
	}
	// Every key must be findable.
	for i := 0; i < n; i++ {
		if _, found, err := tr.Search(key(i)); err != nil || !found {
			t.Fatalf("Search %d: found=%v err=%v", i, found, err)
		}
	}
	// nextLeaf chain: descend to the leftmost leaf and walk it -- must be ordered and complete.
	id := tr.rootID
	for {
		nd, err := tr.loadNode(id)
		if err != nil {
			t.Fatal(err)
		}
		if nd.isLeaf {
			break
		}
		id = nd.children[0]
	}
	var chainCount int
	var prev []byte
	for id != 0 {
		nd, err := tr.loadNode(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range nd.keys {
			if prev != nil && string(prev) >= string(k) {
				t.Fatalf("leaf chain not ordered: %q >= %q", prev, k)
			}
			prev = append([]byte(nil), k...)
			chainCount++
		}
		id = nd.nextLeaf
	}
	if chainCount != n {
		t.Fatalf("leaf chain has %d keys, want %d", chainCount, n)
	}
}

func TestScanOrderedAfterReload(t *testing.T) {
	tr, s := newTree(t, 128)
	keys := []string{"20", "05", "13", "01", "18", "09", "14", "02", "11", "07",
		"16", "03", "19", "08", "12", "04", "17", "06", "15", "10"}
	for _, k := range keys {
		if err := tr.Insert([]byte(k), []byte("v"+k)); err != nil {
			t.Fatal(err)
		}
	}

	// Load the tree again from its root page, the way a reopened database does.
	tr2 := New(s, tr.Root())
	var got []string
	if err := tr2.Scan(func(k, v []byte) bool {
		got = append(got, string(k))
		return true
	}); err != nil {
		t.Fatal(err)
	}
	want := append([]string(nil), keys...)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("scanned %d keys, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("scan order[%d] = %s, want %s", i, got[i], want[i])
		}
	}
}

func TestInvariantsHoldOnSplitTree(t *testing.T) {
	tr, _ := newTree(t, 64) // tiny page -> 3-level tree, exercises splitInternal
	for i := 0; i < 80; i++ {
		k := []byte{byte('A' + i/26), byte('a' + i%26)}
		if err := tr.Insert(k, []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	if err := tr.Check(); err != nil {
		t.Fatalf("invariants should hold on a freshly built tree: %v", err)
	}
	// An empty tree must also be valid.
	empty, _ := newTree(t, 64)
	if err := empty.Check(); err != nil {
		t.Fatalf("empty tree invariants: %v", err)
	}
}

func TestInvariantsCatchBoundaryViolation(t *testing.T) {
	tr, _ := newTree(t, 64)
	// 2-level tree: internal root with leaf children.
	for i := 0; i < 20; i++ {
		k := []byte{byte('a' + i/10), byte('0' + i%10)}
		if err := tr.Insert(k, []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	root, err := tr.loadNode(tr.rootID)
	if err != nil {
		t.Fatal(err)
	}
	if root.isLeaf || len(root.children) < 2 {
		t.Fatalf("test setup: expected split internal root, got isLeaf=%v children=%d", root.isLeaf, len(root.children))
	}
	sep := append([]byte(nil), root.keys[0]...)
	leftID, rightID := root.children[0], root.children[1]
	left, err := tr.loadNode(leftID)
	if err != nil {
		t.Fatal(err)
	}
	right, err := tr.loadNode(rightID)
	if err != nil {
		t.Fatal(err)
	}
	if !left.isLeaf || !right.isLeaf {
		t.Skip("children are not leaves in this shape; skipping targeted boundary test")
	}
	if len(right.keys) == 0 || string(right.keys[0]) != string(sep) {
		t.Fatalf("test setup: right child's first key %q != separator %q", right.keys[0], sep)
	}
	// Move the separator key from the right child to the left: the flat leaf-chain order is
	// preserved (single copy), but the left child now holds a key equal to its upper bound (sep) -> a structural bound violation.
	right.keys = right.keys[1:]
	right.values = right.values[1:]
	left.keys = append(left.keys, sep)
	left.values = append(left.values, []byte("v"))
	if err := tr.storeNode(leftID, left); err != nil {
		t.Fatal(err)
	}
	if err := tr.storeNode(rightID, right); err != nil {
		t.Fatal(err)
	}
	// Flat leaf-chain order is still ascending, so check (d) misses it; the structural check (c) must catch it.
	if err := tr.Check(); err == nil {
		t.Fatal("Check accepted a key equal to the parent separator in the left child; upper bound must be exclusive")
	}
}

func TestDeleteBasic(t *testing.T) {
	tr, _ := newTree(t, 4096)
	for _, k := range []string{"a", "b", "c"} {
		tr.Insert([]byte(k), []byte("v"))
	}
	existed, err := tr.Delete([]byte("b"))
	if err != nil || !existed {
		t.Fatalf("Delete b = (%v,%v)", existed, err)
	}
	if _, found, _ := tr.Search([]byte("b")); found {
		t.Fatal("b still present after delete")
	}
	if _, found, _ := tr.Search([]byte("a")); !found {
		t.Fatal("a wrongly removed")
	}
	if existed, _ := tr.Delete([]byte("zzz")); existed {
		t.Fatal("delete of missing key reported existed")
	}
}

func TestDeleteWithMergeShrinksTree(t *testing.T) {
	tr, _ := newTree(t, 64) // tiny page -> 3-level tree, exercises internal merge
	var keys []string
	for i := 1; i <= 60; i++ {
		keys = append(keys, string([]byte{'0' + byte(i/10), '0' + byte(i%10)}))
	}
	for _, k := range keys {
		tr.Insert([]byte(k), []byte("v"+k))
	}
	for _, k := range keys {
		existed, err := tr.Delete([]byte(k))
		if err != nil || !existed {
			t.Fatalf("Delete %s = (%v,%v)", k, existed, err)
		}
		if err := tr.Check(); err != nil {
			t.Fatalf("invariants broken after deleting %s: %v", k, err)
		}
	}
	var count int
	tr.Scan(func(k, v []byte) bool { count++; return true })
	if count != 0 {
		t.Fatalf("expected empty tree, scanned %d keys", count)
	}
}

func TestDeleteDescendingRebalancesLeftSiblings(t *testing.T) {
	tr, s := newTree(t, 64) // 3-level tree
	var keys []string
	for i := 1; i <= 60; i++ {
		keys = append(keys, string([]byte{'0' + byte(i/10), '0' + byte(i%10)}))
	}
	for _, k := range keys {
		if err := tr.Insert([]byte(k), []byte("v"+k)); err != nil {
			t.Fatal(err)
		}
	}
	// Delete in DESCENDING order -> underflow is always at the right edge -> exercises borrowFromLeft + merge-left.
	for i := len(keys) - 1; i >= 0; i-- {
		k := keys[i]
		existed, err := tr.Delete([]byte(k))
		if err != nil || !existed {
			t.Fatalf("Delete %s = (%v,%v)", k, existed, err)
		}
		if err := tr.Check(); err != nil {
			t.Fatalf("invariants broken after deleting %s: %v", k, err)
		}
		assertNoLeaks(t, tr, s)
	}
	var count int
	tr.Scan(func(k, v []byte) bool { count++; return true })
	if count != 0 {
		t.Fatalf("expected empty tree, scanned %d keys", count)
	}
}

func TestOracleRandomOps(t *testing.T) {
	tr, s := newTree(t, 64) // tiny page -> heavy splitInternal + internal borrow/merge
	oracle := map[string]string{}
	rng := rand.New(rand.NewSource(1)) // fixed seed for reproducibility

	for i := 0; i < 5000; i++ {
		k := []byte{byte('0' + rng.Intn(10)), byte('0' + rng.Intn(10))}
		ks := string(k)
		if rng.Intn(3) == 0 {
			if _, err := tr.Delete(k); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			delete(oracle, ks)
		} else {
			v := []byte("v" + ks + "_" + string(rune('a'+rng.Intn(26))))
			if err := tr.Insert(k, v); err != nil {
				t.Fatalf("Insert: %v", err)
			}
			oracle[ks] = string(v)
		}
		if i%250 == 0 {
			if err := tr.Check(); err != nil {
				t.Fatalf("invariants broken at op %d: %v", i, err)
			}
			assertNoLeaks(t, tr, s)
		}
	}
	for ks, want := range oracle {
		got, found, err := tr.Search([]byte(ks))
		if err != nil || !found || string(got) != want {
			t.Fatalf("Search %s = (%q,%v,%v), want %s", ks, got, found, err, want)
		}
	}
	var scanned []string
	tr.Scan(func(k, v []byte) bool { scanned = append(scanned, string(k)); return true })
	if len(scanned) != len(oracle) {
		t.Fatalf("scan has %d keys, oracle has %d", len(scanned), len(oracle))
	}
	for i := 1; i < len(scanned); i++ {
		if scanned[i-1] >= scanned[i] {
			t.Fatalf("scan not strictly ordered at %d: %s >= %s", i, scanned[i-1], scanned[i])
		}
	}
}

func TestOracleVariableKeySizes(t *testing.T) {
	configs := []struct {
		name   string
		page   int
		maxKey int
		maxVal int
	}{
		{"page64", 64, 8, 6},
		{"page128", 128, 18, 16},
		{"page256", 256, 40, 38},
		{"page4096", 4096, 200, 300},
	}
	for _, cfg := range configs {
		cfg := cfg
		t.Run(cfg.name, func(t *testing.T) {
			tr, s := newTree(t, cfg.page)
			oracle := map[string]string{}
			rng := rand.New(rand.NewSource(42))
			randBytes := func(n int, base byte) []byte {
				b := make([]byte, n)
				for i := range b {
					b[i] = base + byte(rng.Intn(26))
				}
				return b
			}
			for i := 0; i < 4000; i++ {
				kb := randBytes(1+rng.Intn(cfg.maxKey), 'a')
				ks := string(kb)
				if rng.Intn(3) == 0 {
					if _, err := tr.Delete(kb); err != nil {
						t.Fatalf("Delete: %v", err)
					}
					delete(oracle, ks)
				} else {
					vb := randBytes(1+rng.Intn(cfg.maxVal), 'A')
					if err := tr.Insert(kb, vb); err != nil {
						t.Fatalf("Insert: %v", err)
					}
					oracle[ks] = string(vb)
				}
				if i%200 == 0 {
					if err := tr.Check(); err != nil {
						t.Fatalf("invariants at op %d: %v", i, err)
					}
					assertNoLeaks(t, tr, s)
				}
			}
			for ks, want := range oracle {
				got, found, err := tr.Search([]byte(ks))
				if err != nil || !found || string(got) != want {
					t.Fatalf("Search %q: found=%v err=%v got=%q want=%q", ks, found, err, got, want)
				}
			}
			var count int
			tr.Scan(func(k, v []byte) bool { count++; return true })
			if count != len(oracle) {
				t.Fatalf("scan has %d keys, oracle has %d", count, len(oracle))
			}
		})
	}
}

func TestDeleteFreesMergedPages(t *testing.T) {
	tr, s := newTree(t, 64)
	var keys []string
	for i := 1; i <= 60; i++ {
		keys = append(keys, fmt.Sprintf("%02d", i))
	}
	for _, k := range keys {
		if err := tr.Insert([]byte(k), []byte("v"+k)); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range keys {
		if _, err := tr.Delete([]byte(k)); err != nil {
			t.Fatalf("Delete %s: %v", k, err)
		}
		if err := tr.Check(); err != nil {
			t.Fatalf("invariants broken after deleting %s: %v", k, err)
		}
		assertNoLeaks(t, tr, s)
	}
	var reachable int
	if err := tr.Pages(func(pager.PageID) error { reachable++; return nil }); err != nil {
		t.Fatal(err)
	}
	if reachable != 1 {
		t.Fatalf("empty tree reaches %d pages, want 1", reachable)
	}
	if len(s.free) != len(s.pages)-1 {
		t.Fatalf("%d of %d pages free, want all but the root", len(s.free), len(s.pages))
	}
}

func TestPagesVisitsEachReachablePageOnce(t *testing.T) {
	tr, _ := newTree(t, 64)
	for i := 0; i < 100; i++ {
		if err := tr.Insert([]byte(fmt.Sprintf("%03d", i)), []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	// Walk the children by hand to know which pages the tree uses.
	want := map[pager.PageID]bool{}
	var walk func(id pager.PageID)
	walk = func(id pager.PageID) {
		want[id] = true
		n, err := tr.loadNode(id)
		if err != nil {
			t.Fatal(err)
		}
		if !n.isLeaf {
			for _, c := range n.children {
				walk(c)
			}
		}
	}
	walk(tr.Root())

	seen := map[pager.PageID]bool{}
	var order []pager.PageID
	if err := tr.Pages(func(id pager.PageID) error {
		if seen[id] {
			return fmt.Errorf("page %d visited twice", id)
		}
		seen[id] = true
		order = append(order, id)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if order[0] != tr.Root() {
		t.Fatalf("first page visited = %d, want root %d", order[0], tr.Root())
	}
	if len(seen) != len(want) {
		t.Fatalf("visited %d pages, tree has %d", len(seen), len(want))
	}
	for id := range want {
		if !seen[id] {
			t.Fatalf("page %d not visited", id)
		}
	}
}

func TestInsertRejectsOversizedEntry(t *testing.T) {
	tr, s := newTree(t, 64)
	before := s.next
	err := tr.Insert([]byte("k"), make([]byte, 64))
	if !errors.Is(err, ErrEntryTooLarge) {
		t.Fatalf("Insert error = %v, want ErrEntryTooLarge", err)
	}
	if s.next != before {
		t.Fatal("a rejected insert allocated a page")
	}
	if _, found, _ := tr.Search([]byte("k")); found {
		t.Fatal("the rejected key is present")
	}
}

// A leaf of small entries that takes one more large entry must split so that
// both halves fit. Splitting it in the middle by count would put the large
// entries together in a right half that is too big for a page.
func TestInsertSplitsUnevenLeaf(t *testing.T) {
	tr, s := newTree(t, 64) // entries up to 19 bytes
	entries := []struct{ k, v string }{
		{"a", ""}, {"b", ""}, {"c", ""}, // 5 bytes each
		{"d", strings.Repeat("d", 14)}, // 19 bytes
		{"f", strings.Repeat("f", 10)}, // 15 bytes
		{"g", "g"},                     // 6 bytes
	}
	for _, e := range entries {
		if err := tr.Insert([]byte(e.k), []byte(e.v)); err != nil {
			t.Fatalf("Insert %s: %v", e.k, err)
		}
	}
	// The root leaf now holds 62 bytes; another 19-byte entry overflows it.
	if err := tr.Insert([]byte("e"), []byte(strings.Repeat("e", 14))); err != nil {
		t.Fatalf("Insert e: %v", err)
	}
	if err := tr.Check(); err != nil {
		t.Fatal(err)
	}
	assertNoLeaks(t, tr, s)
	for _, k := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		if _, found, err := tr.Search([]byte(k)); err != nil || !found {
			t.Fatalf("Search %s: found=%v err=%v", k, found, err)
		}
	}
}

// The same holds for an internal node whose long keys sit together at one end.
func TestSplitInternalUnevenKeys(t *testing.T) {
	tr, s := newTree(t, 256) // keys up to 79 bytes
	long := func(c string) []byte { return []byte(strings.Repeat(c, 79)) }
	n := &node{keys: [][]byte{[]byte("a"), []byte("b"), []byte("c"), []byte("d"), long("x"), long("y"), long("z")}}
	for i := 0; i <= len(n.keys); i++ {
		n.children = append(n.children, pager.PageID(100+i))
	}
	wantKeys := append([][]byte(nil), n.keys...)
	wantChildren := append([]pager.PageID(nil), n.children...)
	if n.sizeBytes() <= 256 {
		t.Fatalf("test node is %d bytes; it must overflow the page", n.sizeBytes())
	}

	id, err := s.AllocatePage()
	if err != nil {
		t.Fatal(err)
	}
	split, sep, rightID, err := tr.splitInternal(id, n)
	if err != nil || !split {
		t.Fatalf("splitInternal = (%v, %v)", split, err)
	}
	left, err := tr.loadNode(id)
	if err != nil {
		t.Fatal(err)
	}
	right, err := tr.loadNode(rightID)
	if err != nil {
		t.Fatal(err)
	}
	gotKeys := append(append(append([][]byte(nil), left.keys...), sep), right.keys...)
	if fmt.Sprint(gotKeys) != fmt.Sprint(wantKeys) {
		t.Fatalf("keys after the split = %q, want %q", gotKeys, wantKeys)
	}
	gotChildren := append(append([]pager.PageID(nil), left.children...), right.children...)
	if fmt.Sprint(gotChildren) != fmt.Sprint(wantChildren) {
		t.Fatalf("children after the split = %v, want %v", gotChildren, wantChildren)
	}
}

// Small and large entries mixed in one tree: keys starting with a-e are short
// with short values, keys starting with f-j are long or carry values that fill
// a whole entry.
func TestOracleUnevenEntrySizes(t *testing.T) {
	for _, page := range []int{64, 128, 256, 4096} {
		page := page
		t.Run(fmt.Sprintf("page%d", page), func(t *testing.T) {
			tr, s := newTree(t, page)
			max := tr.maxEntryBytes()
			oracle := map[string]string{}
			rng := rand.New(rand.NewSource(7))
			for i := 0; i < 4000; i++ {
				c1, c2 := byte('a'+rng.Intn(10)), byte('0'+rng.Intn(10))
				k := []byte{c1, c2}
				large := c1 >= 'f'
				if large && rng.Intn(2) == 0 {
					k = append(k, []byte(strings.Repeat(".", max-6-rng.Intn(3)))...)
				}
				if rng.Intn(4) == 0 {
					if _, err := tr.Delete(k); err != nil {
						t.Fatalf("op %d: Delete: %v", i, err)
					}
					delete(oracle, string(k))
				} else {
					v := []byte{byte('A' + rng.Intn(26))}
					if large {
						v = []byte(strings.Repeat("V", max-4-len(k)))
					}
					if err := tr.Insert(k, v); err != nil {
						t.Fatalf("op %d: Insert %d+%d bytes: %v", i, len(k), len(v), err)
					}
					oracle[string(k)] = string(v)
				}
				if i%200 == 0 {
					if err := tr.Check(); err != nil {
						t.Fatalf("invariants at op %d: %v", i, err)
					}
					assertNoLeaks(t, tr, s)
				}
			}
			for ks, want := range oracle {
				got, found, err := tr.Search([]byte(ks))
				if err != nil || !found || string(got) != want {
					t.Fatalf("Search %q: found=%v err=%v", ks, found, err)
				}
			}
			var count int
			tr.Scan(func(k, v []byte) bool { count++; return true })
			if count != len(oracle) {
				t.Fatalf("scan has %d keys, oracle has %d", count, len(oracle))
			}
		})
	}
}

func TestScanFrom(t *testing.T) {
	tr, _ := newTree(t, 64)
	var keys []string
	for i := 0; i < 200; i++ {
		keys = append(keys, fmt.Sprintf("%03d", i))
	}
	for _, i := range rand.New(rand.NewSource(3)).Perm(len(keys)) {
		if err := tr.Insert([]byte(keys[i]), []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	from := func(start string, limit int) []string {
		t.Helper()
		var got []string
		if err := tr.ScanFrom([]byte(start), func(k, v []byte) bool {
			got = append(got, string(k))
			return limit == 0 || len(got) < limit
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	check := func(live []string) {
		t.Helper()
		for _, start := range []string{"", "000", "050", "0505", "199", "1990", "999"} {
			var want []string
			for _, k := range live {
				if k >= start {
					want = append(want, k)
				}
			}
			if got := from(start, 0); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("ScanFrom(%q) = %v, want %v", start, got, want)
			}
		}
	}
	check(keys)
	if got := from("050", 3); fmt.Sprint(got) != "[050 051 052]" {
		t.Fatalf("ScanFrom with a stop = %v", got)
	}
	var live []string
	for i, k := range keys {
		if i%2 == 0 {
			if _, err := tr.Delete([]byte(k)); err != nil {
				t.Fatal(err)
			}
		} else {
			live = append(live, k)
		}
	}
	check(live)
}

// guardStore stops a walk that does not end: after maxReads reads it records
// the fact and fails every read, so a missing visited check shows up as a test
// failure instead of an endless loop or a stack overflow.
type guardStore struct {
	*memStore
	maxReads int
	reads    int
	exceeded bool
}

func (g *guardStore) ReadPage(id pager.PageID) (pager.Page, error) {
	g.reads++
	if g.reads > g.maxReads {
		g.exceeded = true
		return nil, errors.New("read budget exceeded")
	}
	return g.memStore.ReadPage(id)
}

// brokenTree builds a tree by hand from the given nodes. Page ids are assigned
// in order starting at 1, and the first node is the root.
func brokenTree(t *testing.T, nodes ...*node) (*Tree, *guardStore) {
	t.Helper()
	g := &guardStore{memStore: newMemStore(64), maxReads: 1000}
	tr := New(g, 1)
	for _, n := range nodes {
		id, err := g.AllocatePage()
		if err != nil {
			t.Fatal(err)
		}
		if err := tr.storeNode(id, n); err != nil {
			t.Fatal(err)
		}
	}
	return tr, g
}

// expectWalkError runs walk and requires that it returns an error without
// reading more pages than the guard allows and without hanging.
func expectWalkError(t *testing.T, name string, g *guardStore, walk func() error) {
	t.Helper()
	g.reads, g.exceeded = 0, false
	done := make(chan error, 1)
	go func() { done <- walk() }()
	select {
	case err := <-done:
		if g.exceeded {
			t.Errorf("%s kept following pages without noticing a revisit (%d reads)", name, g.reads)
		} else if err == nil {
			t.Errorf("%s returned no error for a tree that revisits a page", name)
		}
	case <-time.After(5 * time.Second):
		t.Errorf("%s did not return within 5s", name)
	}
}

func TestCheckAndPagesRejectRevisitedPages(t *testing.T) {
	leaf := func(keys ...string) *node {
		n := &node{isLeaf: true}
		for _, k := range keys {
			n.keys = append(n.keys, []byte(k))
			n.values = append(n.values, []byte("v"))
		}
		return n
	}
	internal := func(keys []string, children ...pager.PageID) *node {
		n := &node{children: children}
		for _, k := range keys {
			n.keys = append(n.keys, []byte(k))
		}
		return n
	}

	cases := []struct {
		name  string
		nodes []*node
	}{
		{"page points at itself", []*node{
			internal(nil, 1),
		}},
		{"two pages point at each other", []*node{
			internal(nil, 2),
			internal(nil, 1),
		}},
		{"cycle below a valid root", []*node{
			internal([]string{"m"}, 2, 3),
			internal(nil, 4),
			leaf("m", "n"),
			internal(nil, 2),
		}},
		{"two children share one leaf", []*node{
			internal([]string{"m"}, 2, 2),
			leaf(),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr, g := brokenTree(t, tc.nodes...)
			expectWalkError(t, "Check", g, tr.Check)
			expectWalkError(t, "Pages", g, func() error {
				return tr.Pages(func(pager.PageID) error { return nil })
			})
		})
	}
}

// The leaf chain is a second set of pointers a damaged file can bend into a
// cycle. Empty leaves are the dangerous case: a walk over them never calls
// back with a key, so the key order check cannot stop it.
func TestCheckRejectsLeafChainCycle(t *testing.T) {
	leaf := func(next pager.PageID, keys ...string) *node {
		n := &node{isLeaf: true, nextLeaf: next}
		for _, k := range keys {
			n.keys = append(n.keys, []byte(k))
			n.values = append(n.values, []byte("v"))
		}
		return n
	}
	root := func(children ...pager.PageID) *node {
		return &node{keys: [][]byte{[]byte("m")}, children: children}
	}

	cases := []struct {
		name  string
		nodes []*node
	}{
		{"empty root leaf links to itself", []*node{
			leaf(1),
		}},
		{"two empty leaves link to each other", []*node{
			root(2, 3),
			leaf(3),
			leaf(2),
		}},
		{"last leaf links back to the first", []*node{
			root(2, 3),
			leaf(3, "a"),
			leaf(2, "n"),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr, g := brokenTree(t, tc.nodes...)
			expectWalkError(t, "Check", g, tr.Check)
		})
	}
}
