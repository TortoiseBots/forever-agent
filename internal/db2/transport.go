package db2

import (
	"fmt"
	"math"
)

// The transport animation tables of the 1.60 client build 70959, as the server's DB2Metadata.h of core commit
// 25be61f58f gives them: the field counts and layout hashes are the Meta structs' (DB2Metadata.h:24173
// TransportAnimationMeta, :24223 TransportRotationMeta), the field names and order the LoadInfo structs' in
// DB2LoadInfo.h. A file holds only the fields its records store; the row's parent (the game object entry) comes from
// Row.Parent, not from a column.
const (
	transportAnimationLayoutHash = 0xE622B105 // TransportAnimationMeta: 3 file fields of 4 (TransportID is the parent)
	transportAnimationFields     = 3
	transportRotationLayoutHash  = 0xD92B0C43 // TransportRotationMeta: 2 file fields of 3 (GameObjectsID is the parent)
	transportRotationFields      = 2
)

// TransportAnimation field indices (TransportAnimationLoadInfo: PosX/Y/Z, SequenceID, TimeIndex, TransportID).
// The first column is one record field holding three floats.
const (
	transportAnimationPos       = 0
	transportAnimationSequence  = 1
	transportAnimationTimeIndex = 2
)

// TransportRotation field indices (TransportRotationLoadInfo: Rot1-4, TimeIndex, GameObjectsID).
const (
	transportRotationRot       = 0
	transportRotationTimeIndex = 1
)

// TransportAnimationRow is one row of TransportAnimation.db2: one point of a transport's path in the game
// object's own frame (before the parent rotation and the stationary position are applied), at TimeIndex
// milliseconds of the path, and the game object entry whose path it belongs to (the parent lookup).
type TransportAnimationRow struct {
	ID          uint32
	Pos         [3]float32
	SequenceID  uint8
	TimeIndex   uint32
	TransportID uint32
}

// TransportRotationRow is one row of TransportRotation.db2: the transport's local rotation (quaternion x, y, z, w)
// at TimeIndex milliseconds of the path, and the game object entry it belongs to (the parent lookup).
type TransportRotationRow struct {
	ID            uint32
	Rot           [4]float32
	TimeIndex     uint32
	GameObjectsID uint32
}

// TransportAnimations reads TransportAnimation.db2's rows. The TransportID is the file's parent lookup; a row
// without one belongs to no game object and is skipped (and counted in the notes), so one odd row does not fail a
// whole run.
func (f *File) TransportAnimations() ([]TransportAnimationRow, []string, error) {
	if err := f.CheckLayout("TransportAnimation.db2", transportAnimationLayoutHash, transportAnimationFields); err != nil {
		return nil, nil, err
	}
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	out := make([]TransportAnimationRow, 0, len(rows))
	unparented := 0
	for _, r := range rows {
		if !r.HasParent || r.Parent == 0 {
			unparented++
			continue
		}
		var t TransportAnimationRow
		t.ID = r.ID
		t.TransportID = r.Parent
		pos, err := f.floatField(r, transportAnimationPos, 3)
		if err != nil {
			return nil, nil, err
		}
		copy(t.Pos[:], pos)
		if t.SequenceID, err = f.byteField(r, transportAnimationSequence); err != nil {
			return nil, nil, err
		}
		timeIndex, err := f.Uint(r, transportAnimationTimeIndex)
		if err != nil {
			return nil, nil, err
		}
		if timeIndex > math.MaxUint32 {
			return nil, nil, fmt.Errorf("record %d, field %d: the time index %d is not a 32-bit number", r.rec, transportAnimationTimeIndex, timeIndex)
		}
		t.TimeIndex = uint32(timeIndex)
		out = append(out, t)
	}
	if unparented > 0 {
		notes = append(notes, fmt.Sprintf("%d TransportAnimation rows have no TransportID parent and are skipped", unparented))
	}
	return out, notes, nil
}

// TransportRotations reads TransportRotation.db2's rows. The GameObjectsID is the file's parent lookup; a row
// without one is skipped (and counted in the notes).
func (f *File) TransportRotations() ([]TransportRotationRow, []string, error) {
	if err := f.CheckLayout("TransportRotation.db2", transportRotationLayoutHash, transportRotationFields); err != nil {
		return nil, nil, err
	}
	rows, notes, err := f.Rows()
	if err != nil {
		return nil, nil, err
	}
	out := make([]TransportRotationRow, 0, len(rows))
	unparented := 0
	for _, r := range rows {
		if !r.HasParent || r.Parent == 0 {
			unparented++
			continue
		}
		var t TransportRotationRow
		t.ID = r.ID
		t.GameObjectsID = r.Parent
		rot, err := f.floatField(r, transportRotationRot, 4)
		if err != nil {
			return nil, nil, err
		}
		copy(t.Rot[:], rot)
		timeIndex, err := f.Uint(r, transportRotationTimeIndex)
		if err != nil {
			return nil, nil, err
		}
		if timeIndex > math.MaxUint32 {
			return nil, nil, fmt.Errorf("record %d, field %d: the time index %d is not a 32-bit number", r.rec, transportRotationTimeIndex, timeIndex)
		}
		t.TimeIndex = uint32(timeIndex)
		out = append(out, t)
	}
	if unparented > 0 {
		notes = append(notes, fmt.Sprintf("%d TransportRotation rows have no GameObjectsID parent and are skipped", unparented))
	}
	return out, notes, nil
}
