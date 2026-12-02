package db2

import (
	"fmt"
	"math"
)

// The taxi path tables of the 1.60 client build 70959, as the server's DB2Metadata.h of core commit 25be61f58f gives
// them: TaxiPathMeta (:22922) and TaxiPathNodeMeta (:22944) carry the field counts, the layout hashes and the parent
// fields (TaxiPath's parent is its FromTaxiNode, TaxiPathNode's its PathID); the field names and order are the
// LoadInfo structs' in DB2LoadInfo.h (:6159-6189). Both files store every meta field, parent columns included.
const (
	taxiPathLayoutHash     = 0xA303DE51 // TaxiPathMeta: 4 file fields of 4
	taxiPathFields         = 4
	taxiPathNodeLayoutHash = 0xFE362E70 // TaxiPathNodeMeta: 9 file fields of 9
	taxiPathNodeFields     = 9
)

// TaxiPath field indices (TaxiPathLoadInfo: ID, FromTaxiNode, ToTaxiNode, Cost). ID is the file's index field, so
// Row.ID carries it; the three columns follow.
const (
	taxiPathFrom = 1
	taxiPathTo   = 2
	taxiPathCost = 3
)

// TaxiPathNode field indices (TaxiPathNodeLoadInfo: LocX/Y/Z, ID, PathID, NodeIndex, ContinentID, Flags, Delay,
// ArrivalEventID, DepartureEventID). The first column is one record field holding three floats.
const (
	taxiPathNodePos            = 0
	taxiPathNodePathID         = 2
	taxiPathNodeNodeIndex      = 3
	taxiPathNodeMapID          = 4
	taxiPathNodeFlags          = 5
	taxiPathNodeDelay          = 6
	taxiPathNodeArrivalEvent   = 7
	taxiPathNodeDepartureEvent = 8
)

// TaxiPathRow is one row of TaxiPath.db2: a taxi path's id, its two end nodes and its cost.
type TaxiPathRow struct {
	ID           uint32
	FromTaxiNode uint16
	ToTaxiNode   uint16
	Cost         uint32
}

// TaxiPathNodeRow is one row of TaxiPathNode.db2: one point of a taxi path (a transport's path among them) in world
// coordinates, its continent and the flags and delay that break the path into legs and stops.
type TaxiPathNodeRow struct {
	ID               uint32
	PathID           uint32
	NodeIndex        int32
	MapID            uint16
	Flags            int32
	Delay            uint32
	ArrivalEventID   int32
	DepartureEventID int32
	Loc              [3]float32
}

// TaxiPaths reads TaxiPath.db2's rows. The file's parent lookup names the from-node; a row without one still names
// the path (the id is the index), so it is kept.
func (f *File) TaxiPaths() ([]TaxiPathRow, []string, error) {
	if err := f.CheckLayout("TaxiPath.db2", taxiPathLayoutHash, taxiPathFields); err != nil {
		return nil, nil, err
	}
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	out := make([]TaxiPathRow, 0, len(rows))
	for _, r := range rows {
		from, err := f.Uint(r, taxiPathFrom)
		if err != nil {
			return nil, nil, err
		}
		if from > math.MaxUint16 {
			return nil, nil, fmt.Errorf("record %d, field %d: the from-node %d is not a 16-bit number", r.rec, taxiPathFrom, from)
		}
		to, err := f.Uint(r, taxiPathTo)
		if err != nil {
			return nil, nil, err
		}
		if to > math.MaxUint16 {
			return nil, nil, fmt.Errorf("record %d, field %d: the to-node %d is not a 16-bit number", r.rec, taxiPathTo, to)
		}
		cost, err := f.Uint(r, taxiPathCost)
		if err != nil {
			return nil, nil, err
		}
		if cost > math.MaxUint32 {
			return nil, nil, fmt.Errorf("record %d, field %d: the cost %d is not a 32-bit number", r.rec, taxiPathCost, cost)
		}
		out = append(out, TaxiPathRow{ID: r.ID, FromTaxiNode: uint16(from), ToTaxiNode: uint16(to), Cost: uint32(cost)})
	}
	return out, notes, nil
}

// TaxiPathNodes reads TaxiPathNode.db2's rows. The PathID is both a column and the file's parent lookup; a row whose
// two disagree is refused, because the server groups the rows by the column while a later reader may trust the
// parent.
func (f *File) TaxiPathNodes() ([]TaxiPathNodeRow, []string, error) {
	if err := f.CheckLayout("TaxiPathNode.db2", taxiPathNodeLayoutHash, taxiPathNodeFields); err != nil {
		return nil, nil, err
	}
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	out := make([]TaxiPathNodeRow, 0, len(rows))
	for _, r := range rows {
		var n TaxiPathNodeRow
		n.ID = r.ID
		pathID, err := f.Uint(r, taxiPathNodePathID)
		if err != nil {
			return nil, nil, err
		}
		if pathID > math.MaxUint32 {
			return nil, nil, fmt.Errorf("record %d, field %d: the path id %d is not a 32-bit number", r.rec, taxiPathNodePathID, pathID)
		}
		n.PathID = uint32(pathID)
		if r.HasParent && r.Parent != n.PathID {
			return nil, nil, fmt.Errorf("record %d: the path id column says %d and the parent lookup %d", r.rec, n.PathID, r.Parent)
		}
		idx, err := f.Int(r, taxiPathNodeNodeIndex)
		if err != nil {
			return nil, nil, err
		}
		if idx < math.MinInt32 || idx > math.MaxInt32 {
			return nil, nil, fmt.Errorf("record %d, field %d: the node index %d is not a 32-bit number", r.rec, taxiPathNodeNodeIndex, idx)
		}
		n.NodeIndex = int32(idx)
		mapID, err := f.Uint(r, taxiPathNodeMapID)
		if err != nil {
			return nil, nil, err
		}
		if mapID > math.MaxUint16 {
			return nil, nil, fmt.Errorf("record %d, field %d: the map id %d is not a 16-bit number", r.rec, taxiPathNodeMapID, mapID)
		}
		n.MapID = uint16(mapID)
		flags, err := f.Int(r, taxiPathNodeFlags)
		if err != nil {
			return nil, nil, err
		}
		if flags < math.MinInt32 || flags > math.MaxInt32 {
			return nil, nil, fmt.Errorf("record %d, field %d: the flags %d are not a 32-bit number", r.rec, taxiPathNodeFlags, flags)
		}
		n.Flags = int32(flags)
		delay, err := f.Uint(r, taxiPathNodeDelay)
		if err != nil {
			return nil, nil, err
		}
		if delay > math.MaxUint32 {
			return nil, nil, fmt.Errorf("record %d, field %d: the delay %d is not a 32-bit number", r.rec, taxiPathNodeDelay, delay)
		}
		n.Delay = uint32(delay)
		if n.ArrivalEventID, err = f.eventID(r, taxiPathNodeArrivalEvent); err != nil {
			return nil, nil, err
		}
		if n.DepartureEventID, err = f.eventID(r, taxiPathNodeDepartureEvent); err != nil {
			return nil, nil, err
		}
		loc, err := f.floatField(r, taxiPathNodePos, 3)
		if err != nil {
			return nil, nil, err
		}
		copy(n.Loc[:], loc)
		out = append(out, n)
	}
	return out, notes, nil
}

// eventID reads a signed 32-bit event id column.
func (f *File) eventID(r Row, field int) (int32, error) {
	v, err := f.Int(r, field)
	if err != nil {
		return 0, err
	}
	if v < math.MinInt32 || v > math.MaxInt32 {
		return 0, fmt.Errorf("record %d, field %d: the event id %d is not a 32-bit number", r.rec, field, v)
	}
	return int32(v), nil
}
