package mapart

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
)

// orderedMap is a JSON object whose keys are emitted in the order the caller gives them. Both bakes key their
// objects by numeric id, and encoding/json sorts map[string] keys byte-wise, which would put row "10" before
// row "9" and UiMap "947" after "1429"; the Python bakes emit numeric order, so the Go ones keep it too.
type orderedMap[V any] []orderedKV[V]

// orderedKV is one key and its value in an orderedMap.
type orderedKV[V any] struct {
	Key string
	Val V
}

// MarshalJSON writes the object in slice order, compact (no spaces), with the keys JSON-quoted.
func (m orderedMap[V]) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, kv := range m {
		if i > 0 {
			buf.WriteByte(',')
		}
		k, err := json.Marshal(kv.Key)
		if err != nil {
			return nil, err
		}
		buf.Write(k)
		buf.WriteByte(':')
		v, err := json.Marshal(kv.Val)
		if err != nil {
			return nil, err
		}
		buf.Write(v)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// writeJSON writes v as compact JSON with no trailing newline, the shape the Python bakes write
// (json.dump(..., separators=(",", ":"))).
func writeJSON(path string, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	return os.WriteFile(path, bytes.TrimRight(buf.Bytes(), "\n"), 0o644)
}

// round1 rounds a yard coordinate to one decimal, the precision both bakes record ring vertices at.
func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

// round2 rounds a yard length to two decimals, the precision zones.json records w_yd/h_yd at.
func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
