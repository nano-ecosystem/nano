// Package record defines the versioned, byte-exact encoding shared by the stores.
package record

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"unicode/utf8"

	"github.com/nano-ecosystem/nano/cluster"
)

// ErrInvalid rejects an invalid, mismatched or unsupported persisted record.
var ErrInvalid = errors.New("seed store: invalid record or transition")

// ValidID rejects lossy encodings and overlong keys before storage access.
func ValidID(id string) bool { return len(id) > 0 && len(id) <= 255 && utf8.ValidString(id) }

func valid(v cluster.SeedVersion) bool {
	if !ValidID(v.Cluster) || v.Epoch > math.MaxInt64 || v.Renewal > math.MaxInt64 || v.Revision > math.MaxInt64 {
		return false
	}
	if v.Owner == "" {
		return v.Boot == "" && v.Renewal == 0 && (v.Epoch != 0 || v.Revision == 0)
	}
	return ValidID(v.Owner) && ValidID(v.Boot) && v.Epoch > 0 && v.Renewal > 0
}

// Transition permits exactly one campaign, renewal, membership write or release.
// A version must never reappear after it has been superseded.
func Transition(old, next cluster.SeedVersion) bool {
	if !valid(old) || !valid(next) || old.Cluster != next.Cluster {
		return false
	}
	if next.Epoch != old.Epoch {
		return next.Epoch == old.Epoch+1 && next.Renewal == 1 && next.Revision == old.Revision
	}
	if old.Owner == "" {
		return false
	}
	if next.Owner == "" {
		return next.Revision == old.Revision
	}
	if old.Owner != next.Owner || old.Boot != next.Boot {
		return false
	}
	return (next.Renewal == old.Renewal+1 && next.Revision == old.Revision) ||
		(next.Renewal == old.Renewal && next.Revision == old.Revision+1)
}

// Encode creates a canonical record. Zero epoch denotes absence, never a stored value.
func Encode(r cluster.SeedRecord) ([]byte, error) {
	if !valid(r.Version) || r.Epoch == 0 || len(r.Snapshot) > 512<<10 || r.Revision == 0 && len(r.Snapshot) != 0 {
		return nil, ErrInvalid
	}
	return json.Marshal(r)
}

// Decode refuses corruption and unknown encodings rather than treating them as absence.
func Decode(ns string, b []byte) (cluster.SeedRecord, error) {
	var r cluster.SeedRecord
	if json.Unmarshal(b, &r) != nil || r.Cluster != ns {
		return cluster.SeedRecord{}, ErrInvalid
	}
	check, err := Encode(r)
	if err != nil || !bytes.Equal(b, check) {
		return cluster.SeedRecord{}, ErrInvalid
	}
	return r, nil
}
