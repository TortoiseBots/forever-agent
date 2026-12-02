package db2

// The taxi path readers' layout guard: a file with another field count or layout hash must be refused, because its
// columns would be read as another table's.

import "testing"

func TestTaxiPathNodeRefusesAnotherLayout(t *testing.T) {
	f := &File{TotalFieldCount: 8, LayoutHash: taxiPathNodeLayoutHash}
	if _, _, err := f.TaxiPathNodes(); err == nil {
		t.Fatal("a file with 8 fields is not TaxiPathNode.db2")
	}
	f = &File{TotalFieldCount: taxiPathNodeFields, LayoutHash: 0}
	if _, _, err := f.TaxiPathNodes(); err == nil {
		t.Fatal("another layout hash is not the 1.60 TaxiPathNode")
	}
}

func TestTaxiPathRefusesAnotherLayout(t *testing.T) {
	f := &File{TotalFieldCount: taxiPathFields + 1, LayoutHash: taxiPathLayoutHash}
	if _, _, err := f.TaxiPaths(); err == nil {
		t.Fatal("a file with 5 fields is not TaxiPath.db2")
	}
	f = &File{TotalFieldCount: taxiPathFields, LayoutHash: taxiPathNodeLayoutHash}
	if _, _, err := f.TaxiPaths(); err == nil {
		t.Fatal("another layout hash is not the 1.60 TaxiPath")
	}
}
