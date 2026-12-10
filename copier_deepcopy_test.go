package copier_test

import (
	"errors"
	"testing"

	"github.com/jinzhu/copier"
)

type snapshotAttr struct {
	Key   string
	Value string
}

type snapshotItem struct {
	SKU      string
	Qty      int
	Tags     []string
	Attrs    map[string]string
	Children []*snapshotItem
	Parent   *snapshotItem
}

type snapshotOrder struct {
	ID     string
	Items  []snapshotItem
	Labels map[string][]string
	Meta   map[string]interface{}
}

func newSnapshotOrder() snapshotOrder {
	return snapshotOrder{
		ID: "order-1",
		Items: []snapshotItem{
			{
				SKU:   "sku-1",
				Qty:   1,
				Tags:  []string{"fresh", "cold"},
				Attrs: map[string]string{"color": "red"},
			},
			{
				SKU:   "sku-2",
				Qty:   2,
				Tags:  []string{"fragile"},
				Attrs: map[string]string{"size": "L"},
			},
		},
		Labels: map[string][]string{"a": {"x", "y"}},
		Meta:   map[string]interface{}{"note": "hello"},
	}
}

func mutateSnapshot(t *testing.T, snap *snapshotOrder) {
	t.Helper()
	snap.Items[0].Qty = 999
	snap.Items[0].Tags[0] = "mutated"
	snap.Items[0].Attrs["color"] = "mutated"
	snap.Labels["a"][0] = "mutated"
	snap.Meta["note"] = "mutated"
}

func checkOriginalUntouched(t *testing.T, from snapshotOrder) {
	t.Helper()
	if from.Items[0].Qty != 1 {
		t.Errorf("source item qty was mutated: %v", from.Items[0].Qty)
	}
	if from.Items[0].Tags[0] != "fresh" {
		t.Errorf("source item tag was mutated: %v", from.Items[0].Tags[0])
	}
	if from.Items[0].Attrs["color"] != "red" {
		t.Errorf("source item attr was mutated: %v", from.Items[0].Attrs["color"])
	}
	if from.Labels["a"][0] != "x" {
		t.Errorf("source label was mutated: %v", from.Labels["a"][0])
	}
	if from.Meta["note"] != "hello" {
		t.Errorf("source meta was mutated: %v", from.Meta["note"])
	}
}

func TestDeepCopySnapshotIsolationZeroValueDest(t *testing.T) {
	from := newSnapshotOrder()
	var snap snapshotOrder
	if err := copier.CopyWithOption(&snap, &from, copier.Option{DeepCopy: true}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	mutateSnapshot(t, &snap)
	checkOriginalUntouched(t, from)
}

func TestDeepCopySnapshotIsolationPreallocatedDest(t *testing.T) {
	from := newSnapshotOrder()
	snap := snapshotOrder{
		Items: make([]snapshotItem, len(from.Items)),
	}
	for i := range snap.Items {
		snap.Items[i].Tags = make([]string, len(from.Items[i].Tags))
	}
	if err := copier.CopyWithOption(&snap, &from, copier.Option{DeepCopy: true}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	mutateSnapshot(t, &snap)
	checkOriginalUntouched(t, from)
}

func TestDeepCopySnapshotIsolationAppendBuiltDest(t *testing.T) {
	from := newSnapshotOrder()
	var snap snapshotOrder
	for range from.Items {
		snap.Items = append(snap.Items, snapshotItem{Tags: []string{"stale"}})
	}
	if err := copier.CopyWithOption(&snap, &from, copier.Option{DeepCopy: true}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(snap.Items) != len(from.Items) {
		t.Fatalf("expected %d items, got %d", len(from.Items), len(snap.Items))
	}
	mutateSnapshot(t, &snap)
	checkOriginalUntouched(t, from)
}

func TestDeepCopySnapshotBothDirections(t *testing.T) {
	from := newSnapshotOrder()
	var snap snapshotOrder
	if err := copier.CopyWithOption(&snap, &from, copier.Option{DeepCopy: true}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// mutating the original must not leak into the snapshot either
	from.Items[0].Qty = 555
	from.Items[0].Tags[0] = "changed"
	from.Items[0].Attrs["color"] = "changed"
	if snap.Items[0].Qty != 1 || snap.Items[0].Tags[0] != "fresh" || snap.Items[0].Attrs["color"] != "red" {
		t.Errorf("snapshot changed when source was mutated: %+v", snap.Items[0])
	}
}

func TestDeepCopyCyclicParentPointer(t *testing.T) {
	root := &snapshotItem{SKU: "root", Qty: 1}
	child := &snapshotItem{SKU: "child", Qty: 2, Parent: root}
	root.Children = []*snapshotItem{child}

	var snap snapshotItem
	if err := copier.CopyWithOption(&snap, root, copier.Option{DeepCopy: true}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(snap.Children) != 1 {
		t.Fatalf("expected 1 child, got %d", len(snap.Children))
	}
	if snap.Children[0] == root.Children[0] {
		t.Errorf("child pointer was shared with source")
	}
	if snap.Children[0].Parent == nil {
		t.Fatalf("parent pointer was not copied")
	}
	if snap.Children[0].Parent == root {
		t.Errorf("parent pointer points into the source graph")
	}
	if snap.Children[0].Parent != &snap {
		t.Errorf("parent pointer should reference the copied root")
	}

	// mutate through the back reference; source must stay untouched
	snap.Children[0].Parent.Qty = 999
	if root.Qty != 1 {
		t.Errorf("source root qty was mutated through back reference: %v", root.Qty)
	}
}

func TestDeepCopyCyclicMap(t *testing.T) {
	from := map[string]interface{}{"name": "root"}
	from["self"] = from

	var to map[string]interface{}
	if err := copier.CopyWithOption(&to, &from, copier.Option{DeepCopy: true}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	self, ok := to["self"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected self reference to be a map, got %T", to["self"])
	}
	self["name"] = "mutated"
	if from["name"] != "root" {
		t.Errorf("source map was mutated through self reference: %v", from["name"])
	}
}

func TestDeepCopyCyclicSliceThroughInterface(t *testing.T) {
	from := make([]interface{}, 1)
	from[0] = from

	var to []interface{}
	if err := copier.CopyWithOption(&to, &from, copier.Option{DeepCopy: true}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	inner, ok := to[0].([]interface{})
	if !ok {
		t.Fatalf("expected self reference to be a slice, got %T", to[0])
	}
	inner[0] = "mutated"
	if _, unchanged := from[0].([]interface{}); !unchanged {
		t.Errorf("source slice was mutated through self reference: %v", from[0])
	}
}

func TestDeepCopyFieldTypeMismatchReturnsError(t *testing.T) {
	type fromStruct struct {
		Name string
		Tags []string
	}
	type toStruct struct {
		Name string
		Tags string
	}

	from := fromStruct{Name: "a", Tags: []string{"x"}}
	var to toStruct

	err := copier.CopyWithOption(&to, &from, copier.Option{DeepCopy: true})
	if err == nil {
		t.Fatalf("expected an error for incompatible field types, got nil")
	}
	if !errors.Is(err, copier.ErrFieldTypeMismatch) {
		t.Fatalf("expected ErrFieldTypeMismatch, got %v", err)
	}

	// default behavior stays lenient
	to = toStruct{}
	if err := copier.Copy(&to, &from); err != nil {
		t.Fatalf("expected nil error without DeepCopy, got %v", err)
	}
}

func TestDeepCopyEmptySourceFieldIsNotAnError(t *testing.T) {
	type fromStruct struct {
		Name string
		Tags []string
	}
	type toStruct struct {
		Name string
		Tags string
	}

	from := fromStruct{Name: "a"}
	var to toStruct
	if err := copier.CopyWithOption(&to, &from, copier.Option{DeepCopy: true}); err != nil {
		t.Fatalf("empty source field should not raise an error, got %v", err)
	}
	if to.Name != "a" {
		t.Errorf("Name should be copied")
	}
}

func BenchmarkDeepCopyOrder100K(b *testing.B) {
	order := snapshotOrder{ID: "order-bench", Labels: map[string][]string{"a": {"x"}}, Meta: map[string]interface{}{"note": "n"}}
	for i := 0; i < 100000; i++ {
		order.Items = append(order.Items, snapshotItem{
			SKU:   "sku",
			Qty:   i,
			Tags:  []string{"t1", "t2"},
			Attrs: map[string]string{"color": "red"},
		})
	}
	opt := copier.Option{DeepCopy: true}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var snap snapshotOrder
		if err := copier.CopyWithOption(&snap, &order, opt); err != nil {
			b.Fatalf("unexpected error: %v", err)
		}
	}
}
