package events

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"strings"
)

// isVolatileKey reports whether a payload key is excluded from determinism
// hashes: wall-clock timestamps and durations, and the run identifier
// (SeasonStarted.season_id), which differs between two runs of the same
// season and seed.
func isVolatileKey(k string) bool {
	return k == "ts" || k == "duration_ms" || k == "season_id" || strings.HasPrefix(k, "wall_")
}

// CanonicalPayload returns the payload with volatile keys removed (at every
// depth), object keys sorted and numbers preserved exactly.
func CanonicalPayload(raw json.RawMessage) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("canonicalize payload: %w", err)
	}
	out, err := json.Marshal(strip(v))
	if err != nil {
		return nil, fmt.Errorf("canonicalize payload: %w", err)
	}
	return out, nil
}

func strip(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if isVolatileKey(k) {
				delete(t, k)
				continue
			}
			t[k] = strip(child)
		}
		return t
	case []any:
		for i := range t {
			t[i] = strip(t[i])
		}
		return t
	default:
		return v
	}
}

// Hasher accumulates the determinism hash over events in sequence order.
type Hasher struct {
	h hash.Hash
	n int
}

// NewHasher returns an empty Hasher.
func NewHasher() *Hasher { return &Hasher{h: sha256.New()} }

// Add folds one event into the hash: its type and canonical payload.
func (hs *Hasher) Add(e Event) error {
	c, err := CanonicalPayload(e.Payload)
	if err != nil {
		return fmt.Errorf("event seq %d: %w", e.Seq, err)
	}
	hs.h.Write([]byte(e.Type))
	hs.h.Write([]byte{0})
	hs.h.Write(c)
	hs.h.Write([]byte{'\n'})
	hs.n++
	return nil
}

// Sum returns the hex digest.
func (hs *Hasher) Sum() string { return hex.EncodeToString(hs.h.Sum(nil)) }

// Count returns how many events were hashed.
func (hs *Hasher) Count() int { return hs.n }
